package simulation

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

var update = flag.Bool("update", false, "rewrite golden report files in testdata/reports")

// jsonGoldenFixtures also get a JSON golden report. One is enough to
// pin the JSON field names; text goldens cover every fixture.
var jsonGoldenFixtures = []string{"telemetry-gaps"}

func runFixture(t *testing.T, f Fixture) Report {
	t.Helper()
	r, err := Run(f, scheduling.NewEngine())
	if err != nil {
		t.Fatalf("Run(%s) unexpected error: %v", f.Name, err)
	}
	return r
}

func TestRunBundledFixtures(t *testing.T) {
	for _, f := range loadBundledFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			r := runFixture(t, f)

			if !r.Expectation.Passed {
				t.Fatalf("expectations failed:\n%s", strings.Join(r.Expectation.Mismatches, "\n"))
			}
			if got := len(r.Ranking) + len(r.Rejected); got != r.Candidates ||
				r.Candidates != len(f.Candidates()) {
				t.Fatalf("ranking %d + rejected %d != candidates %d",
					len(r.Ranking), len(r.Rejected), r.Candidates)
			}

			total := 0
			for _, n := range r.Reasons {
				total += n
			}
			if total != len(r.Rejected) {
				t.Fatalf("reason counts sum to %d, want %d", total, len(r.Rejected))
			}

			// The top group is a non-empty prefix of scores within the
			// tolerance; the rest follows by score descending.
			group := topGroupSize(r.Ranking)
			if r.Found && group == 0 {
				t.Fatal("ranking has no top group")
			}
			for i, g := range r.Ranking {
				if g.Rank != i+1 {
					t.Fatalf("Ranking[%d].Rank = %d", i, g.Rank)
				}
				if g.TopGroup != (i < group) {
					t.Fatalf("Ranking[%d].TopGroup = %v, top group is not a prefix", i, g.TopGroup)
				}
				minTop := math.Round((bestScore(r.Ranking)-f.Request.ScoreTolerance)*1e6) / 1e6
				if g.TopGroup != (g.Score >= minTop) {
					t.Fatalf("Ranking[%d] score %v, TopGroup = %v, threshold %v", i, g.Score, g.TopGroup, minTop)
				}
				if i > group && g.Score > r.Ranking[i-1].Score {
					t.Fatalf("ranking not sorted by score at rank %d", g.Rank)
				}
			}
			for _, g := range r.Rejected {
				if g.Detail == "" {
					t.Fatalf("rejection %s/%s (%s) has no detail", g.NodeName, g.GPUUUID, g.Reason)
				}
			}

			if r.Found != (r.Selected != nil) ||
				(r.Found && *r.Selected != r.Ranking[0]) {
				t.Fatalf("Selected = %+v, want Ranking[0] when found", r.Selected)
			}
		})
	}
}

func TestRunGoldenReports(t *testing.T) {
	for _, f := range loadBundledFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			r := runFixture(t, f)

			var text bytes.Buffer
			if err := WriteText(&text, r); err != nil {
				t.Fatal(err)
			}
			checkGolden(t, filepath.Join("testdata", "reports", f.Name+".txt"), text.Bytes())

			if slices.Contains(jsonGoldenFixtures, f.Name) {
				var js bytes.Buffer
				if err := WriteJSON(&js, r); err != nil {
					t.Fatal(err)
				}
				checkGolden(t, filepath.Join("testdata", "reports", f.Name+".json"), js.Bytes())
			}
		})
	}
}

func checkGolden(t *testing.T, path string, got []byte) {
	t.Helper()

	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden file (run with -update): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is out of date (run with -update and review the diff)\ngot:\n%s", path, got)
	}
}

func TestWriteJSONRoundTrip(t *testing.T) {
	f, err := Load(filepath.Join("testdata", "fixtures", "lexical-tie.json"))
	if err != nil {
		t.Fatal(err)
	}
	r := runFixture(t, f)

	var buf bytes.Buffer
	if err := WriteJSON(&buf, r); err != nil {
		t.Fatal(err)
	}

	var got Report
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("report JSON does not decode: %v", err)
	}
	if got.Request.MaxTelemetryAge != Duration(2*time.Minute) ||
		got.Selected == nil || *got.Selected != *r.Selected ||
		!slices.Equal(got.Ranking, r.Ranking) {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if !strings.Contains(buf.String(), `"maxTelemetryAge": "2m0s"`) {
		t.Fatalf("duration must be encoded as a string:\n%s", buf.String())
	}
}

func TestRunSummary(t *testing.T) {
	f, err := Parse([]byte(validFixtureJSON))
	if err != nil {
		t.Fatal(err)
	}

	got := runFixture(t, f).Summary
	want := "Selected node-a/GPU-0 with score 86.000; 1 of 2 candidates eligible, 1 rejected." +
		" It was the only eligible GPU."
	if got != want {
		t.Fatalf("Summary =\n%q\nwant\n%q", got, want)
	}
}

func TestRejectionDetail(t *testing.T) {
	req := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
	}
	reading := func(v float64, age time.Duration) *telemetry.Reading {
		return &telemetry.Reading{Value: v, ObservedAt: testNow.Add(-age)}
	}
	sample := func(temp, util *telemetry.Reading) telemetry.Sample {
		return telemetry.Sample{
			NodeName: testNodeA, GPUUUID: testGPU0,
			TemperatureCelsius: temp, UtilizationPercent: util,
		}
	}
	fresh := reading(50, 0)

	tests := []struct {
		name   string
		sample telemetry.Sample
		reason string
		copies int
		want   string
	}{
		{
			name:   "empty Node name",
			sample: telemetry.Sample{GPUUUID: "GPU-0"},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "empty Node name",
		},
		{
			name:   "empty Node name and UUID",
			sample: telemetry.Sample{},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "empty Node name and GPU UUID",
		},
		{
			name:   "whitespace-only Node name, padded UUID",
			sample: telemetry.Sample{NodeName: " ", GPUUUID: "GPU-0 "},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "empty Node name; leading or trailing whitespace in GPU UUID",
		},
		{
			name:   "padded Node name and UUID",
			sample: telemetry.Sample{NodeName: "\tnode-a", GPUUUID: " GPU-0"},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "leading or trailing whitespace in Node name and GPU UUID",
		},
		{
			name:   "duplicate",
			sample: sample(fresh, fresh),
			reason: scheduling.ReasonDuplicateGPU,
			copies: 3,
			want:   "3 samples reported for the same Node and GPU UUID",
		},
		{
			name:   "both readings missing",
			sample: sample(nil, nil),
			reason: scheduling.ReasonMissingTelemetry,
			want:   "no temperature or utilization reading",
		},
		{
			name:   "utilization missing",
			sample: sample(fresh, nil),
			reason: scheduling.ReasonMissingTelemetry,
			want:   "no utilization reading",
		},
		{
			name:   "invalid value",
			sample: sample(fresh, reading(150, 0)),
			reason: scheduling.ReasonInvalidTelemetry,
			want:   "invalid utilization value",
		},
		{
			name:   "future temperature",
			sample: sample(reading(50, -30*time.Second), fresh),
			reason: scheduling.ReasonFutureTelemetry,
			want:   "temperature observed 30s in the future",
		},
		{
			name:   "stale utilization",
			sample: sample(fresh, reading(10, 3*time.Minute)),
			reason: scheduling.ReasonStaleTelemetry,
			want:   "utilization is 3m0s old, limit 2m0s",
		},
		{
			name:   "future checked per reading in Filter order",
			sample: sample(reading(50, 5*time.Minute), reading(10, -time.Second)),
			reason: scheduling.ReasonStaleTelemetry,
			want:   "temperature is 5m0s old, limit 2m0s",
		},
		{
			name:   "temperature exceeded",
			sample: sample(reading(80.5, 0), fresh),
			reason: scheduling.ReasonTemperatureExceeded,
			want:   "temperature 80.5 °C exceeds limit 80 °C",
		},
		{
			name:   "utilization exceeded",
			sample: sample(fresh, reading(97, 0)),
			reason: scheduling.ReasonUtilizationExceeded,
			want:   "utilization 97 % exceeds limit 90 %",
		},
		{
			name:   "unknown reason",
			sample: sample(fresh, fresh),
			reason: "SomethingElse",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rejectionDetail(tt.sample, tt.reason, tt.copies, req, testNow)
			if got != tt.want {
				t.Fatalf("rejectionDetail() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRejectionDetailMemory(t *testing.T) {
	req := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
		MemoryRequestMiB:      8192,
	}
	reading := func(v float64, age time.Duration) *telemetry.Reading {
		return &telemetry.Reading{Value: v, ObservedAt: testNow.Add(-age)}
	}
	sample := func(used, free, reserved *telemetry.Reading) telemetry.Sample {
		return telemetry.Sample{
			NodeName: testNodeA, GPUUUID: testGPU0,
			TemperatureCelsius: reading(50, 0), UtilizationPercent: reading(10, 0),
			MemoryUsedMiB: used, MemoryFreeMiB: free, MemoryReservedMiB: reserved,
		}
	}

	tests := []struct {
		name   string
		sample telemetry.Sample
		reason string
		want   string
	}{
		{
			name:   "unknown capacity",
			sample: sample(reading(1024, 0), nil, nil),
			reason: scheduling.ReasonUnknownMemoryCapacity,
			want:   "no free memory reading, 8192 MiB requested",
		},
		{
			name:   "insufficient with total",
			sample: sample(reading(15873, 0), reading(8191, 0), reading(512, 0)),
			reason: scheduling.ReasonInsufficientMemory,
			want:   "free memory 8191 MiB below request 8192 MiB (total 24576 MiB)",
		},
		{
			name:   "insufficient without reserved: no total",
			sample: sample(reading(15873, 0), reading(8191, 0), nil),
			reason: scheduling.ReasonInsufficientMemory,
			want:   "free memory 8191 MiB below request 8192 MiB",
		},
		{
			name:   "insufficient without used: no total",
			sample: sample(nil, reading(100, 0), reading(512, 0)),
			reason: scheduling.ReasonInsufficientMemory,
			want:   "free memory 100 MiB below request 8192 MiB",
		},
		{
			name:   "stale free memory",
			sample: sample(nil, reading(40960, 3*time.Minute), nil),
			reason: scheduling.ReasonStaleTelemetry,
			want:   "free memory is 3m0s old, limit 2m0s",
		},
		{
			name:   "future free memory",
			sample: sample(nil, reading(40960, -10*time.Second), nil),
			reason: scheduling.ReasonFutureTelemetry,
			want:   "free memory observed 10s in the future",
		},
		{
			name:   "invalid free memory",
			sample: sample(nil, reading(-1, 0), nil),
			reason: scheduling.ReasonInvalidTelemetry,
			want:   "invalid memory free value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rejectionDetail(tt.sample, tt.reason, 1, req, testNow)
			if got != tt.want {
				t.Fatalf("rejectionDetail() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunExpectationMismatches(t *testing.T) {
	f, err := Load(filepath.Join("testdata", "fixtures", "hotspot-rack.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Edit expectations after Validate so the engine result disagrees.
	wrongScore := 70.0
	f.Nodes[5].GPUs[0].Expect.Score = &wrongScore // rack-c-node-2/GPU-c2-0, really 86
	f.Nodes[0].GPUs[0].Expect.Reason = scheduling.ReasonStaleTelemetry
	f.Expect.SelectedGPU = "GPU-c2-2"

	r := runFixture(t, f)
	if r.Expectation.Passed {
		t.Fatal("Expectation.Passed = true, want false")
	}

	want := []string{
		"expected but not produced: rack-a-node-1/GPU-a1-0 rejected StaleTelemetry",
		"expected but not produced: rack-c-node-2/GPU-c2-0 eligible score=70.000000",
		"produced but not expected: rack-a-node-1/GPU-a1-0 rejected TemperatureExceeded",
		"produced but not expected: rack-c-node-2/GPU-c2-0 eligible score=86.000000",
		"decision: got rack-c-node-2/GPU-c2-0 score=86.000000, want rack-c-node-2/GPU-c2-2 score=86.000000",
	}
	if !slices.Equal(r.Expectation.Mismatches, want) {
		t.Fatalf("Mismatches =\n%s\nwant\n%s",
			strings.Join(r.Expectation.Mismatches, "\n"), strings.Join(want, "\n"))
	}

	var text bytes.Buffer
	if err := WriteText(&text, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Expectations: FAIL (5)\n  - expected but not produced") {
		t.Fatalf("text report does not list failures:\n%s", text.String())
	}
}

// fakeEngine returns a fixed Decision, to prove Run refuses to explain
// a decision that contradicts itself.
type fakeEngine struct {
	decision scheduling.Decision
	err      error
}

func (e fakeEngine) Select(
	[]scheduling.Candidate,
	scheduling.Request,
	time.Time,
) (scheduling.Decision, error) {
	return e.decision, e.err
}

func TestRunRejectsInconsistentEngine(t *testing.T) {
	f, err := Parse([]byte(validFixtureJSON))
	if err != nil {
		t.Fatal(err)
	}
	real, err := scheduling.NewEngine().Select(f.Candidates(), f.SchedulingRequest(), f.EvaluatedAt)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		engine  fakeEngine
		wantErr string
	}{
		{
			name:    "engine error",
			engine:  fakeEngine{err: errors.New("boom")},
			wantErr: "select failed: boom",
		},
		{
			name: "found without eligible ranking",
			engine: fakeEngine{decision: func() scheduling.Decision {
				d := real
				d.Found = false
				return d
			}()},
			wantErr: "Found=false with 1 eligible GPUs",
		},
		{
			name: "found with empty ranking",
			engine: fakeEngine{decision: func() scheduling.Decision {
				d := real
				d.Ranking = nil
				return d
			}()},
			wantErr: "Found=true with 0 eligible GPUs",
		},
		{
			name: "different winner",
			engine: fakeEngine{decision: func() scheduling.Decision {
				d := real
				d.SelectedGPU = "GPU-1"
				return d
			}()},
			wantErr: "selected node-a/GPU-1",
		},
		{
			name: "different score",
			engine: fakeEngine{decision: func() scheduling.Decision {
				d := real
				d.Score = 70
				return d
			}()},
			wantErr: "disagrees with ranking",
		},
		{
			name: "different rejections",
			engine: fakeEngine{decision: func() scheduling.Decision {
				d := real
				d.Rejections = nil
				return d
			}()},
			wantErr: "engine decision covers 1 of 2 candidates (1 ranked, 0 rejected)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Run(f, tt.engine)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Run() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestRunInvalidRequest(t *testing.T) {
	f, err := Parse([]byte(validFixtureJSON))
	if err != nil {
		t.Fatal(err)
	}
	f.Request.MaxUtilizationPercent = 0 // bypasses Validate on purpose

	_, err = Run(f, scheduling.NewEngine())
	if !errors.Is(err, scheduling.ErrInvalidRequest) {
		t.Fatalf("Run() error = %v, want ErrInvalidRequest", err)
	}

	// An engine that ignores the invalid request is still refused.
	_, err = Run(f, fakeEngine{})
	if !errors.Is(err, scheduling.ErrInvalidRequest) {
		t.Fatalf("Run() error = %v, want ErrInvalidRequest", err)
	}
}
