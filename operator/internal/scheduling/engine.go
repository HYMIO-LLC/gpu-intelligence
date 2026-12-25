package scheduling

import "time"

// DefaultEngine is the decision engine: Filter, then Rank, then the
// first ranked candidate. It is stateless and safe for concurrent use.
//
// It returns a recommendation only. It does not reserve GPUs,
// bind Pods, or modify Kubernetes objects.
type DefaultEngine struct{}

var _ Engine = DefaultEngine{}

// NewEngine returns the decision engine.
func NewEngine() DefaultEngine {
	return DefaultEngine{}
}

// Select recommends one GPU for a single-GPU workload.
//
// An invalid request returns an error wrapping ErrInvalidRequest.
// When no candidate is eligible, Found is false, the selection fields
// keep their zero values, and the result is not an error.
//
// The winner is the first entry of Rank: the request's
// CurrentPlacement when it is eligible and in the top group, otherwise
// the first GPU of the top group in tie-break order. With ScoreTolerance 0 that is the highest
// score, ties broken by the TieBreakKey hash when a key is set, then
// NodeName, then GPUUUID. With a tolerance, Score is the winner's own
// score and can be up to ScoreTolerance below the best eligible score.
// The same inputs produce the same Decision regardless of candidate
// order.
//
// Rejections lists only candidates removed by Filter. Eligible GPUs
// that are not chosen are not rejections; they are in Ranking, which
// is the Rank result the selection was taken from.
func (DefaultEngine) Select(
	candidates []Candidate,
	request Request,
	now time.Time,
) (Decision, error) {
	filtered, err := Filter(candidates, request, now)
	if err != nil {
		return Decision{}, err
	}

	ranked := Rank(filtered.Eligible, request)
	decision := Decision{Rejections: filtered.Rejections, Ranking: ranked}
	if len(ranked) == 0 {
		return decision, nil
	}

	winner := ranked[0]
	decision.Found = true
	decision.SelectedNode = winner.Candidate.Sample.NodeName
	decision.SelectedGPU = winner.Candidate.Sample.GPUUUID
	decision.Score = winner.Score
	return decision, nil
}
