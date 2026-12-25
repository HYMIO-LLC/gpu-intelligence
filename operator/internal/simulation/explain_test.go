package simulation

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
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
	got := Fixture{Request: explain.RequestFrom(want)}.SchedulingRequest()
	if got != want {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
}

func TestRequestFromWithoutPlacement(t *testing.T) {
	if p := explain.RequestFrom(scheduling.Request{}).CurrentPlacement; p != nil {
		t.Fatalf("explain.RequestFrom(zero placement).CurrentPlacement = %+v, want nil", p)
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
	if err := explain.WriteText(&decision, r.Report); err != nil {
		t.Fatal(err)
	}

	got := decision.String()
	for _, unwanted := range []string{"Fixture:", "Expectations:"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("explain.WriteText() contains %q:\n%s", unwanted, got)
		}
	}
	// The rest is the fixture report between its first line and the
	// expectations block.
	want := full.String()
	want = want[strings.Index(want, "\n")+1 : strings.Index(want, "\nExpectations:")]
	if got != want {
		t.Fatalf("explain.WriteText() =\n%s\nwant\n%s", got, want)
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
