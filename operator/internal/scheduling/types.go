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

	// CurrentPlacement is the GPU the workload already uses or was last
	// recommended. The zero value means none. It is selected while it is
	// eligible and in the top group; otherwise the normal winner is
	// selected. It never makes a rejected GPU eligible, never changes a
	// score and never widens the top group, so with ScoreTolerance 0 it
	// only wins exact ties. The engine keeps no state: the caller passes
	// the placement on every request.
	CurrentPlacement Placement
}

// Placement identifies one GPU on one Node.
type Placement struct {
	NodeName string
	GPUUUID  string
}

// IsZero reports whether neither field is set.
func (p Placement) IsZero() bool {
	return p.NodeName == "" && p.GPUUUID == ""
}

// matches reports whether c is the GPU p names. The zero Placement
// matches nothing.
func (p Placement) matches(c Candidate) bool {
	return !p.IsZero() &&
		c.Sample.NodeName == p.NodeName &&
		c.Sample.GPUUUID == p.GPUUUID
}

// Candidate represents one GPU being considered for placement.
type Candidate struct {
	Sample telemetry.Sample

	// ClaimedMiB is memory already promised to earlier decisions on
	// this GPU and not yet released, in MiB. The caller computes it from
	// its claims; the engine keeps no state. It is subtracted from the
	// free memory reading before admission, only when the request
	// states a memory need, and never changes the score. Zero means no
	// claims. NaN, infinite or negative values reject the GPU with
	// ReasonInvalidClaim.
	ClaimedMiB float64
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

	// Ranking lists the eligible candidates in Rank order. When Found
	// is true, Ranking[0] is the selection. It is empty, not nil, when
	// nothing is eligible.
	Ranking []Ranked
}

// Ranked is an eligible candidate in preference order.
type Ranked struct {
	Candidate Candidate
	Score     float64

	// TopGroup is true when Score is within ScoreTolerance of the best
	// score. The first top-group entry is the engine's selection.
	TopGroup bool

	// Current is true when the candidate is the request's
	// CurrentPlacement, whether or not it is in the top group.
	Current bool
}

// Engine evaluates GPUs and returns a scheduling recommendation.
type Engine interface {
	Select(
		candidates []Candidate,
		request Request,
		now time.Time,
	) (Decision, error)
}
