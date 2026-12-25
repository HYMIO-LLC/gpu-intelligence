package simulation

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
)

// histogram returns the sample count and sum of a registered histogram.
func histogram(t *testing.T, reg *prometheus.Registry, name string) (uint64, float64) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == name {
			h := f.GetMetric()[0].GetHistogram()
			return h.GetSampleCount(), h.GetSampleSum()
		}
	}
	return 0, 0
}

// counter returns the value of the counter series whose label values
// are values, in label name order (cause before result), or 0 when there is none.
func counter(t *testing.T, reg *prometheus.Registry, name string, values ...string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			var got []string
			for _, l := range m.GetLabel() {
				got = append(got, l.GetValue())
			}
			if slices.Equal(got, values) {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func TestSchedulingMetricsObserve(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := explain.NewSchedulingMetrics(reg)

	selected := loadReport(t, "hotspot-rack")       // 24 candidates, 16 eligible
	outage := loadReport(t, "telemetry-outage")     // nothing selected
	placement := loadReport(t, "current-placement") // kept, negative margin
	m.Observe(selected.Report, 20*time.Millisecond)
	m.Observe(outage.Report, 2*time.Second)
	m.Observe(placement.Report, time.Millisecond)

	decisions := "hymio_gpu_scheduling_decisions_total"
	if got := counter(t, reg, decisions, explain.CauseNone, explain.ResultSelected); got != 2 {
		t.Errorf("selected decisions = %v, want 2", got)
	}
	if got := counter(t, reg, decisions, explain.CauseTelemetryUnavailable, explain.ResultNoSelection); got != 1 {
		t.Errorf("TelemetryUnavailable decisions = %v, want 1", got)
	}
	for reason, n := range outage.Reasons {
		want := float64(n + selected.Reasons[reason] + placement.Reasons[reason])
		if got := counter(t, reg, "hymio_gpu_scheduling_rejections_total", reason); got != want {
			t.Errorf("rejections{reason=%q} = %v, want %v", reason, got, want)
		}
	}

	tests := []struct {
		name      string
		wantCount uint64
		wantSum   float64
	}{
		{"hymio_gpu_scheduling_candidates", 3, float64(selected.Candidates + outage.Candidates + placement.Candidates)},
		{"hymio_gpu_scheduling_eligible_candidates", 3, float64(len(selected.Ranking) + len(placement.Ranking))},
		{"hymio_gpu_scheduling_selected_score", 2, selected.Ranking[0].Score + 85.3},
		// hotspot-rack leads by 3.5; current-placement keeps a GPU 0.7
		// above the runner-up in tie-break order.
		{"hymio_gpu_scheduling_decision_margin", 2, 3.5 + 0.7},
		{"hymio_gpu_scheduling_top_group_size", 2, 1 + 3},
		{"hymio_gpu_scheduling_decision_duration_seconds", 3, 2.021},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			count, sum := histogram(t, reg, tt.name)
			if count != tt.wantCount || !nearlyEqual(sum, tt.wantSum) {
				t.Fatalf("count, sum = %d, %v; want %d, %v", count, sum, tt.wantCount, tt.wantSum)
			}
		})
	}
}

func nearlyEqual(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}

// TestSchedulingMetricsCardinality checks that every bundled fixture
// together produces only the bounded label sets: result, cause and
// reason, never a Node or GPU.
func TestSchedulingMetricsCardinality(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := explain.NewSchedulingMetrics(reg)
	for _, f := range loadBundledFixtures(t) {
		m.Observe(runFixture(t, f).Report, time.Millisecond)
	}

	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"result": true, "cause": true, "reason": true}
	for _, f := range families {
		if !strings.HasPrefix(f.GetName(), "hymio_gpu_scheduling_") {
			t.Errorf("metric %s lacks the hymio_gpu_scheduling_ prefix", f.GetName())
		}
		for _, metric := range f.GetMetric() {
			for _, l := range metric.GetLabel() {
				if !allowed[l.GetName()] {
					t.Errorf("%s has label %q", f.GetName(), l.GetName())
				}
			}
		}
		if f.GetName() == "hymio_gpu_scheduling_rejections_total" && len(f.GetMetric()) > len(knownReasons) {
			t.Errorf("%d rejection series, want at most %d", len(f.GetMetric()), len(knownReasons))
		}
		if f.GetName() == "hymio_gpu_scheduling_decisions_total" && len(f.GetMetric()) > 5 {
			t.Errorf("%d decision series, want at most 5", len(f.GetMetric()))
		}
		if f.GetType() == dto.MetricType_GAUGE {
			t.Errorf("%s is a gauge; scheduling metrics are counters and histograms", f.GetName())
		}
	}
}
