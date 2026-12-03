package scheduling

import (
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// Request describes the constraints for a single-GPU workload.
type Request struct {
	MaxTemperatureCelsius float64
	MaxUtilizationPercent float64
	MaxTelemetryAge       time.Duration

	// TieBreakKey identifies the workload being placed, for example a
	// Pod UID. Equal keys give equal decisions; different keys spread
	// across tied GPUs. Empty keeps the NodeName/GPUUUID order.
	TieBreakKey string

	// ScoreTolerance, in score points, widens the top group to every
	// eligible GPU scoring at least best − ScoreTolerance. The winner
	// is the first of that group in tie-break order. Zero means only
	// GPUs tied at the best score compete. A non-zero value requires
	// TieBreakKey.
	ScoreTolerance float64

	// MemoryRequestMiB is the GPU memory the workload needs, in MiB.
	// A GPU is eligible only when its free memory reading is present,
	// fresh and at least this large. Zero means the caller did not ask
	// for the check, not that the workload needs no memory. Memory
	// does not affect the score.
	MemoryRequestMiB float64
}

// Candidate represents one GPU being considered for placement.
type Candidate struct {
	Sample telemetry.Sample
}

// Rejection describes why a candidate cannot be selected.
type Rejection struct {
	NodeName string
	GPUUUID  string
	Reason   string
}

// Decision describes the result of evaluating GPU candidates.
// No Kubernetes resources are modified.
type Decision struct {
	// Found indicates whether an eligible GPU was selected.
	Found bool

	// Selection fields are meaningful only when Found is true.
	SelectedNode string
	SelectedGPU  string
	Score        float64

	// Rejections records why other candidates were excluded.
	Rejections []Rejection
}

// Ranked is an eligible candidate in preference order.
type Ranked struct {
	Candidate Candidate
	Score     float64

	// TopGroup is true when Score is within ScoreTolerance of the best
	// score. The first top-group entry is the engine's selection.
	TopGroup bool
}

// Engine evaluates GPUs and returns a scheduling recommendation.
type Engine interface {
	Select(
		candidates []Candidate,
		request Request,
		now time.Time,
	) (Decision, error)
}
