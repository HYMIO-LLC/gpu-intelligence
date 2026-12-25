package simulation

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// TestExplainMatchesRun proves that a decision explained from bare
// candidates is the fixture report without expectations.
func TestExplainMatchesRun(t *testing.T) {
	for _, f := range loadBundledFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			want := runFixture(t, f)
			want.Expectation = Expectation{}

			got, err := Explain(
				f.Name,
				f.Candidates(),
				f.SchedulingRequest(),
				f.EvaluatedAt,
				scheduling.NewEngine(),
			)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Explain() =\n%+v\nwant\n%+v", got, want)
			}
		})
	}
}

func TestExplainInvalidRequest(t *testing.T) {
	_, err := Explain("", nil, scheduling.Request{}, testNow, scheduling.NewEngine())
	if err == nil {
		t.Fatal("Explain() with an empty request returned no error")
	}
}

func TestRequestFromRoundTrip(t *testing.T) {
	want := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
		TieBreakKey:           "pod-1",
		ScoreTolerance:        2,
		MemoryRequestMiB:      8192,
		CurrentPlacement:      scheduling.Placement{NodeName: "node-a", GPUUUID: "GPU-a"},
	}
	got := Fixture{Request: RequestFrom(want)}.SchedulingRequest()
	if got != want {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
}

func TestRequestFromWithoutPlacement(t *testing.T) {
	if p := RequestFrom(scheduling.Request{}).CurrentPlacement; p != nil {
		t.Fatalf("RequestFrom(zero placement).CurrentPlacement = %+v, want nil", p)
	}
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
		analysisCandidate("pl-node-a", "GPU-a", 40, 20), // 86
		analysisCandidate(tiedNode, tiedGPU, 40, 20),    // 86, tie
		analysisCandidate(lowNode, lowGPU, 40, 40),      // 72
		analysisCandidate(hotNode, hotGPU, 95, 0),       // TemperatureExceeded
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
			req := analysisRequest()
			req.CurrentPlacement = scheduling.Placement{NodeName: tt.node, GPUUUID: tt.gpu}
			r, err := Explain("", tt.candidates, req, testNow, scheduling.NewEngine())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(r.Summary, tt.wantSummary) {
				t.Fatalf("Summary = %q, want suffix %q", r.Summary, tt.wantSummary)
			}
			var text bytes.Buffer
			if err := WriteDecisionText(&text, r); err != nil {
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
	r, err := Explain("", []scheduling.Candidate{analysisCandidate("node-a", "GPU-a", 40, 20)},
		analysisRequest(), testNow, scheduling.NewEngine())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := logMap(t, r)["currentKept"]; ok {
		t.Fatal("currentKept logged without a current placement")
	}
}

func TestLogValuesWithoutName(t *testing.T) {
	r := loadReport(t, "single-node")
	r.Fixture = ""

	m := logMap(t, r)
	if _, ok := m["fixture"]; ok {
		t.Fatal("LogValues() has a fixture key for an unnamed report")
	}
	if m[keySelectedNode] != r.Selected.NodeName {
		t.Fatalf("selectedNode = %v, want %s", m[keySelectedNode], r.Selected.NodeName)
	}
}

func TestWriteDecisionText(t *testing.T) {
	r := loadReport(t, "memory-capacity")

	var full, decision bytes.Buffer
	if err := WriteText(&full, r); err != nil {
		t.Fatal(err)
	}
	if err := WriteDecisionText(&decision, r); err != nil {
		t.Fatal(err)
	}

	got := decision.String()
	for _, unwanted := range []string{"Fixture:", "Expectations:"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("WriteDecisionText() contains %q:\n%s", unwanted, got)
		}
	}
	// The rest is the fixture report between its first line and the
	// expectations block.
	want := full.String()
	want = want[strings.Index(want, "\n")+1 : strings.Index(want, "\nExpectations:")]
	if got != want {
		t.Fatalf("WriteDecisionText() =\n%s\nwant\n%s", got, want)
	}
}

// TestRankingPeakTemperature checks that a smoothed sample shows its
// peak next to the average, and that samples without a peak omit it.
func TestRankingPeakTemperature(t *testing.T) {
	f, err := Load("testdata/fixtures/peak-temperature.json")
	if err != nil {
		t.Fatal(err)
	}
	r := runFixture(t, f)

	wantPeaks := map[string]*float64{
		"GPU-s2-0": new(78.0),
		"GPU-s1-2": nil,
		"GPU-s1-0": new(80.0),
	}
	if len(r.Ranking) != len(wantPeaks) {
		t.Fatalf("ranking has %d GPUs, want %d", len(r.Ranking), len(wantPeaks))
	}
	for _, g := range r.Ranking {
		want := wantPeaks[g.GPUUUID]
		got := g.PeakTemperatureCelsius
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%s peak = %v, want %v", g.GPUUUID, got, want)
		}
	}
}
