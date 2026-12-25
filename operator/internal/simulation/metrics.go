package simulation

import (
	"math"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Label values of hymio_gpu_scheduling_decisions_total.
const (
	ResultSelected    = "selected"
	ResultNoSelection = "no_selection"
	CauseNone         = "none"
)

// SchedulingMetrics records explained scheduling decisions as
// Prometheus metrics (the Week 7 draft plus the top group size).
//
// Labels are only result, cause and reason, so the series count is
// fixed: 5 decision series, one rejection series per Filter reason and
// fixed histogram buckets. There are no Node or GPU labels, and no
// free memory or "available GPU" metrics: eligible is not available,
// because nothing is reserved.
type SchedulingMetrics struct {
	decisions  *prometheus.CounterVec
	rejections *prometheus.CounterVec
	candidates prometheus.Histogram
	eligible   prometheus.Histogram
	score      prometheus.Histogram
	margin     prometheus.Histogram
	topGroup   prometheus.Histogram
	duration   prometheus.Histogram
}

// DecisionDurationBuckets are the hymio_gpu_scheduling_decision_duration_seconds
// buckets, in seconds. From the Week 10 Day 2 benchmarks: the engine
// alone stays below 1 ms up to 512 candidates; a decision including the
// snapshot takes tens of milliseconds at 3 Nodes and about 2 s at 100
// Nodes with a 1 m window. The last bucket is the decision command's
// default 1 m budget.
var DecisionDurationBuckets = []float64{
	0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60,
}

// NewSchedulingMetrics registers the scheduling collectors with reg.
// Pass an isolated registry in tests and in the read-only decision
// command; nothing is served until decisions are served.
func NewSchedulingMetrics(reg prometheus.Registerer) *SchedulingMetrics {
	countBuckets := []float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256}
	m := &SchedulingMetrics{
		decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "hymio_gpu_scheduling_decisions_total",
			Help: "Scheduling decisions by result (selected, no_selection) and no-selection cause (none when selected).",
		}, []string{"result", "cause"}),
		rejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "hymio_gpu_scheduling_rejections_total",
			Help: "GPU candidates rejected by the scheduling filter, by reason.",
		}, []string{"reason"}),
		candidates: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "hymio_gpu_scheduling_candidates",
			Help:    "GPU candidates per scheduling decision.",
			Buckets: countBuckets,
		}),
		eligible: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "hymio_gpu_scheduling_eligible_candidates",
			Help:    "Eligible GPU candidates per scheduling decision. Eligible is not available: nothing is reserved.",
			Buckets: countBuckets,
		}),
		score: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "hymio_gpu_scheduling_selected_score",
			Help:    "Heuristic score of the selected GPU, 0 to 100.",
			Buckets: prometheus.LinearBuckets(10, 10, 10),
		}),
		margin: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "hymio_gpu_scheduling_decision_margin",
			Help: "Selected score minus the runner-up score, with two or more eligible GPUs. " +
				"Negative with a score tolerance or a kept current placement.",
			Buckets: []float64{0, 0.5, 1, 2, 5, 10, 25},
		}),
		topGroup: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "hymio_gpu_scheduling_top_group_size",
			Help:    "GPUs in the top group (within the score tolerance of the best score) per selecting decision.",
			Buckets: []float64{1, 2, 4, 8, 16, 32, 64},
		}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "hymio_gpu_scheduling_decision_duration_seconds",
			Help:    "Wall time of one scheduling decision, including the telemetry snapshot when the caller builds one.",
			Buckets: DecisionDurationBuckets,
		}),
	}
	reg.MustRegister(
		m.decisions,
		m.rejections,
		m.candidates,
		m.eligible,
		m.score,
		m.margin,
		m.topGroup,
		m.duration,
	)
	return m
}

// Observe records one explained decision and how long it took. It is
// safe on a nil receiver, which records nothing. Score, margin and top
// group are recorded only when a GPU was selected; margin only with a
// runner-up.
func (m *SchedulingMetrics) Observe(r Report, duration time.Duration) {
	if m == nil {
		return
	}

	result, cause := ResultSelected, CauseNone
	if !r.Found {
		result, cause = ResultNoSelection, r.NoSelectionCause
	}
	m.decisions.WithLabelValues(result, cause).Inc()
	for reason, n := range r.Reasons {
		m.rejections.WithLabelValues(reason).Add(float64(n))
	}
	m.candidates.Observe(float64(r.Candidates))
	m.eligible.Observe(float64(len(r.Ranking)))
	m.duration.Observe(duration.Seconds())

	if !r.Found {
		return
	}
	m.score.Observe(r.Ranking[0].Score)
	m.topGroup.Observe(float64(topGroupSize(r.Ranking)))
	if len(r.Ranking) > 1 {
		m.margin.Observe(math.Round((r.Ranking[0].Score-r.Ranking[1].Score)*1e6) / 1e6)
	}
}
