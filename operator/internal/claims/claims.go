// Package claims sums the GPU memory promised to earlier decisions so
// that the scheduling engine can subtract it before admission.
//
// It keeps no state and never reads the clock: the caller lists the
// claims (from GPUPlacementRequest status) and passes the decision's
// now. It never decides placement and never writes claims.
package claims

import (
	"math"
	"slices"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// Claim is memory promised to one decided request on one GPU.
type Claim struct {
	NodeName  string
	GPUUUID   string
	MemoryMiB int64
	ExpiresAt time.Time
}

// Active reports whether the claim still holds at now. A claim is
// active until, not including, ExpiresAt.
func (c Claim) Active(now time.Time) bool {
	return now.Before(c.ExpiresAt)
}

// valid reports whether the claim can be trusted: a positive amount, a
// Node, a GPU and an expiry. An invalid claim is never ignored, because
// ignoring it would release memory early.
func (c Claim) valid() bool {
	return c.MemoryMiB > 0 && c.NodeName != "" && c.GPUUUID != "" && !c.ExpiresAt.IsZero()
}

// Apply returns a copy of candidates with ClaimedMiB set to the sum of
// the claims active at now on each candidate's Node and GPU.
//
// A claim on a GPU that is not a candidate has no effect. An invalid
// claim makes ClaimedMiB of its GPU NaN, so the engine rejects that GPU
// with ReasonInvalidClaim instead of failing every decision; expiry
// does not excuse an invalid claim. ClaimedMiB already set on a
// candidate is replaced. The input slice is not modified.
func Apply(
	candidates []scheduling.Candidate,
	claims []Claim,
	now time.Time,
) []scheduling.Candidate {
	type gpuKey struct{ node, gpu string }
	claimed := map[gpuKey]float64{}
	for _, c := range claims {
		k := gpuKey{c.NodeName, c.GPUUUID}
		switch {
		case !c.valid():
			claimed[k] = math.NaN()
		case c.Active(now):
			claimed[k] += float64(c.MemoryMiB)
		}
	}

	out := slices.Clone(candidates)
	for i := range out {
		out[i].ClaimedMiB = claimed[gpuKey{out[i].Sample.NodeName, out[i].Sample.GPUUUID}]
	}
	return out
}
