package explain

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

func testRequest() scheduling.Request {
	return scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
	}
}

// testCandidate has fresh readings; at 40 °C its score is 100 - 0.7 *
// util.
func testCandidate(node, uuid string, temp, util float64) scheduling.Candidate {
	return scheduling.Candidate{Sample: telemetry.Sample{
		NodeName:           node,
		GPUUUID:            uuid,
		TemperatureCelsius: &telemetry.Reading{Value: temp, ObservedAt: testNow},
		UtilizationPercent: &telemetry.Reading{Value: util, ObservedAt: testNow},
	}}
}

func withFree(c scheduling.Candidate, freeMiB, claimedMiB float64) scheduling.Candidate {
	c.Sample.MemoryFreeMiB = &telemetry.Reading{Value: freeMiB, ObservedAt: testNow}
	c.ClaimedMiB = claimedMiB
	return c
}

func explainOrFail(t *testing.T, cs []scheduling.Candidate, req scheduling.Request) Report {
	t.Helper()
	r, err := Explain(cs, req, testNow, scheduling.NewEngine())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func logMap(t *testing.T, r Report) map[string]any {
	t.Helper()
	kv := r.LogValues()
	if len(kv)%2 != 0 {
		t.Fatalf("LogValues() has odd length %d", len(kv))
	}
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			t.Fatalf("LogValues()[%d] = %v, want string key", i, kv[i])
		}
		m[key] = kv[i+1]
	}
	return m
}

func TestExplainInvalidRequest(t *testing.T) {
	_, err := Explain(nil, scheduling.Request{}, testNow, scheduling.NewEngine())
	if !errors.Is(err, scheduling.ErrInvalidRequest) {
		t.Fatalf("Explain() error = %v, want ErrInvalidRequest", err)
	}
}

type fakeEngine struct {
	decision scheduling.Decision
	err      error
}

func (e fakeEngine) Select([]scheduling.Candidate, scheduling.Request, time.Time) (scheduling.Decision, error) {
	return e.decision, e.err
}

func TestExplainRejectsInconsistentEngine(t *testing.T) {
	cs := []scheduling.Candidate{testCandidate(testNodeA, testGPU0, 40, 20)}
	real, err := scheduling.NewEngine().Select(cs, testRequest(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		engine  fakeEngine
		wantErr string
	}{
		{"engine error", fakeEngine{err: errors.New("boom")}, "select failed: boom"},
		{"found without ranking", fakeEngine{decision: scheduling.Decision{Found: true}}, "Found=true with 0 eligible GPUs"},
		{"other winner", fakeEngine{decision: func() scheduling.Decision {
			d := real
			d.SelectedNode = "node-b"
			return d
		}()}, "selected node-b/GPU-0"},
		{"candidate missing", fakeEngine{decision: scheduling.Decision{Ranking: []scheduling.Ranked{}}}, "covers 0 of 1 candidates"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Explain(cs, testRequest(), testNow, tt.engine)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Explain() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestExplainSummary(t *testing.T) {
	keyed := testRequest()
	keyed.TieBreakKey = "pod-1"
	tolerant := keyed
	tolerant.ScoreTolerance = 2

	a := testCandidate("node-a", "GPU-a", 40, 20) // 86
	b := testCandidate("node-b", "GPU-b", 40, 20) // 86
	c := testCandidate("node-c", "GPU-c", 40, 22) // 84.6
	hot := testCandidate("node-d", "GPU-d", 95, 0)
	tests := []struct {
		name       string
		candidates []scheduling.Candidate
		req        scheduling.Request
		want       string
		wantCause  string
	}{
		{"no candidates", nil, testRequest(), "No eligible GPU: there are no candidates.", CauseNoCandidates},
		{"all rejected", []scheduling.Candidate{hot}, testRequest(),
			"No eligible GPU: all 1 candidates rejected (TemperatureExceeded 1).", CauseLimitsExceeded},
		{"lead", []scheduling.Candidate{a, c}, testRequest(),
			"It leads node-c/GPU-c (84.600) by 1.400.", ""},
		{"tie by names", []scheduling.Candidate{a, b}, testRequest(),
			"2 GPUs tie at 86.000; the tie-break (NodeName, then GPUUUID) chose it.", ""},
		{"tie by key", []scheduling.Candidate{a, b}, keyed,
			"the tie-break (tie-break key hash, then NodeName, GPUUUID) chose it.", ""},
		{"tolerance", []scheduling.Candidate{a, c}, tolerant,
			"2 GPUs within tolerance 2 of the best score 86.000;", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := explainOrFail(t, tt.candidates, tt.req)
			if !strings.Contains(r.Summary, tt.want) {
				t.Fatalf("Summary = %q, want it to contain %q", r.Summary, tt.want)
			}
			if r.NoSelectionCause != tt.wantCause {
				t.Fatalf("NoSelectionCause = %q, want %q", r.NoSelectionCause, tt.wantCause)
			}
		})
	}
}

// TestExplainClaims checks the claim shown on ranking rows and in the
// InsufficientMemory detail, and that no claim shows nothing.
func TestExplainClaims(t *testing.T) {
	req := testRequest()
	req.MemoryRequestMiB = 16000
	cs := []scheduling.Candidate{
		withFree(testCandidate("node-a", "GPU-a", 40, 10), 24000, 16000),
		withFree(testCandidate("node-b", "GPU-b", 40, 20), 40000, 16000),
		withFree(testCandidate("node-c", "GPU-c", 40, 30), 32000, 0),
	}
	r := explainOrFail(t, cs, req)

	if len(r.Ranking) != 2 || *r.Ranking[0].ClaimedMiB != 16000 || r.Ranking[1].ClaimedMiB != nil {
		t.Fatalf("Ranking = %+v, want GPU-b with 16000 claimed, then GPU-c without", r.Ranking)
	}
	want := "free 24000 MiB, claimed 16000 MiB, available 8000 MiB below request 16000 MiB"
	if len(r.Rejected) != 1 || r.Rejected[0].Detail != want {
		t.Fatalf("Rejected = %+v, want detail %q", r.Rejected, want)
	}

	data, err := json.Marshal(r.Ranking)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), `"claimedMiB"`); got != 1 {
		t.Fatalf("claimedMiB appears %d times in %s, want once", got, data)
	}

	// Without a memory request claims are ignored and not shown.
	r = explainOrFail(t, cs, testRequest())
	for _, g := range r.Ranking {
		if g.ClaimedMiB != nil || g.MemoryFreeMiB != nil {
			t.Fatalf("row %+v shows memory without a memory request", g)
		}
	}
}

func TestRequestRoundTrip(t *testing.T) {
	want := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
		TieBreakKey:           "pod-1",
		ScoreTolerance:        2,
		MemoryRequestMiB:      8192,
		CurrentPlacement:      scheduling.Placement{NodeName: testNodeA, GPUUUID: testGPU0},
	}
	r := RequestFrom(want)
	if got := r.Scheduling(); got != want {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}

	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back Request
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Scheduling(); got != want {
		t.Fatalf("JSON round trip = %+v (%s), want %+v", got, data, want)
	}
	if !strings.Contains(string(data), `"maxTelemetryAge":"2m0s"`) {
		t.Fatalf("JSON %s lacks the duration string", data)
	}
	if err := json.Unmarshal([]byte(`{"maxTelemetryAge": 120}`), &back); err == nil {
		t.Fatal("a numeric duration was accepted")
	}
}

func TestWriteText(t *testing.T) {
	req := testRequest()
	req.MemoryRequestMiB = 8192
	r := explainOrFail(t, []scheduling.Candidate{
		withFree(testCandidate("node-a", "GPU-a", 40, 20), 24000, 0),
		withFree(testCandidate("node-b", "GPU-b", 40, 20), 4000, 0),
	}, req)

	var b bytes.Buffer
	if err := WriteText(&b, r); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, want := range []string{
		"Request:   max 80 °C, max 90 %, max age 2m0s, memory 8192 MiB\n",
		"FREE MiB",
		"selected",
		"InsufficientMemory  free memory 4000 MiB below request 8192 MiB",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("text lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Fixture:") || strings.Contains(got, " \n") {
		t.Fatalf("text has a fixture line or trailing spaces:\n%s", got)
	}
}

func TestLogValues(t *testing.T) {
	selected := logMap(t, explainOrFail(t, []scheduling.Candidate{
		testCandidate("node-a", "GPU-a", 40, 20),
		testCandidate("node-b", "GPU-b", 40, 30),
	}, testRequest()))
	if _, ok := selected["fixture"]; ok {
		t.Fatal("LogValues() has a fixture key")
	}
	if selected["selectedNode"] != "node-a" || selected["margin"] != 7.0 || selected["topGroup"] != 1 {
		t.Fatalf("LogValues() = %v", selected)
	}

	none := logMap(t, explainOrFail(t, nil, testRequest()))
	if none["noSelectionCause"] != CauseNoCandidates || none["found"] != false {
		t.Fatalf("LogValues() = %v", none)
	}
}

func TestSchedulingMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewSchedulingMetrics(reg)
	m.Observe(explainOrFail(t, []scheduling.Candidate{
		testCandidate("node-a", "GPU-a", 40, 20),
		testCandidate("node-b", "GPU-b", 95, 0),
	}, testRequest()), 10*time.Millisecond)
	m.Observe(explainOrFail(t, nil, testRequest()), time.Millisecond)

	if got := testutil.ToFloat64(m.decisions.WithLabelValues(ResultSelected, CauseNone)); got != 1 {
		t.Errorf("selected decisions = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.decisions.WithLabelValues(ResultNoSelection, CauseNoCandidates)); got != 1 {
		t.Errorf("NoCandidates decisions = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.rejections.WithLabelValues(scheduling.ReasonTemperatureExceeded)); got != 1 {
		t.Errorf("TemperatureExceeded rejections = %v, want 1", got)
	}
	if got := testutil.CollectAndCount(m.margin); got != 1 {
		t.Errorf("margin series = %d, want 1", got)
	}
}

func TestSchedulingMetricsNilSafe(t *testing.T) {
	var m *SchedulingMetrics
	m.Observe(explainOrFail(t, nil, testRequest()), time.Second)
}

// TestExplainCurrentPlacement covers where a current placement can end
// up: kept, outside the top group, rejected or gone from the snapshot.
func TestExplainCurrentPlacement(t *testing.T) {
	const (
		tiedNode, tiedGPU = "pl-node-b", "GPU-b"
		lowNode, lowGPU   = "pl-node-c", "GPU-c"
		hotNode, hotGPU   = "pl-node-d", "GPU-d"
	)
	cs := []scheduling.Candidate{
		testCandidate("pl-node-a", "GPU-a", 40, 20), // 86
		testCandidate(tiedNode, tiedGPU, 40, 20),    // 86, tie
		testCandidate(lowNode, lowGPU, 40, 40),      // 72
		testCandidate(hotNode, hotGPU, 95, 0),       // TemperatureExceeded
	}
	tests := []struct {
		name        string
		node, gpu   string
		candidates  []scheduling.Candidate
		wantSummary string
		wantNote    string
		wantKept    bool
	}{
		{
			name: "kept in a tie", node: tiedNode, gpu: tiedGPU, candidates: cs,
			wantSummary: "It is the current placement, kept inside the top group of 2 (best score 86.000).",
			wantNote:    "selected, current placement",
			wantKept:    true,
		},
		{
			name: "outside the top group", node: lowNode, gpu: lowGPU, candidates: cs,
			wantSummary: "chose it. The current placement pl-node-c/GPU-c (72.000) is outside the top group.",
			wantNote:    "current placement, outside the top group",
		},
		{
			name: "rejected by Filter", node: hotNode, gpu: hotGPU, candidates: cs,
			wantSummary: "The current placement pl-node-d/GPU-d is rejected (TemperatureExceeded).",
		},
		{
			name: "not in the snapshot", node: "node-x", gpu: "GPU-x", candidates: cs,
			wantSummary: "The current placement node-x/GPU-x is not in the snapshot.",
		},
		{
			name: "only eligible GPU", node: lowNode, gpu: lowGPU, candidates: cs[2:],
			wantSummary: "It was the only eligible GPU. It is the current placement.",
			wantNote:    "selected, current placement",
			wantKept:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := testRequest()
			req.CurrentPlacement = scheduling.Placement{NodeName: tt.node, GPUUUID: tt.gpu}
			r, err := Explain(tt.candidates, req, testNow, scheduling.NewEngine())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(r.Summary, tt.wantSummary) {
				t.Fatalf("Summary = %q, want suffix %q", r.Summary, tt.wantSummary)
			}
			var text bytes.Buffer
			if err := WriteText(&text, r); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text.String(), "current "+tt.node+"/"+tt.gpu) {
				t.Fatalf("text request line misses the placement:\n%s", text.String())
			}
			if tt.wantNote != "" && !strings.Contains(text.String(), tt.wantNote) {
				t.Fatalf("text misses note %q:\n%s", tt.wantNote, text.String())
			}
			if got := logMap(t, r)["currentKept"]; got != tt.wantKept {
				t.Fatalf("currentKept = %v, want %v", got, tt.wantKept)
			}
		})
	}
}

func TestLogValuesWithoutPlacementOmitsCurrentKept(t *testing.T) {
	r, err := Explain([]scheduling.Candidate{testCandidate(testNodeA, "GPU-a", 40, 20)},
		testRequest(), testNow, scheduling.NewEngine())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := logMap(t, r)["currentKept"]; ok {
		t.Fatal("currentKept logged without a current placement")
	}
}

func TestWithFailedFetches(t *testing.T) {
	none := explainOrFail(t, nil, testRequest())
	got := WithFailedFetches(none, 2, 3)
	if got.NoSelectionCause != CauseTelemetryUnavailable ||
		got.Summary != "No eligible GPU: there are no candidates; the telemetry fetch failed for 2 of 3 Nodes." {
		t.Fatalf("WithFailedFetches() = %q, %q", got.NoSelectionCause, got.Summary)
	}
	if got := WithFailedFetches(none, 0, 3); got.NoSelectionCause != CauseNoCandidates {
		t.Fatalf("no failed fetch: cause = %q, want NoCandidates", got.NoSelectionCause)
	}
	selected := explainOrFail(t, []scheduling.Candidate{testCandidate(testNodeA, testGPU0, 40, 20)}, testRequest())
	if got := WithFailedFetches(selected, 1, 2); got.Summary != selected.Summary || got.NoSelectionCause != "" {
		t.Fatalf("a selection was changed: %+v", got)
	}
}
