package scheduling

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// Accepted temperature limit range in degrees Celsius.
// It matches the GPUHealthPolicy MaxTemperatureCelsius schema.
const (
	MinTemperatureLimitCelsius = 1
	MaxTemperatureLimitCelsius = 120
)

// MaxScoreTolerance is the largest accepted Request.ScoreTolerance,
// in score points. 10 points equal about 14 % utilization.
const MaxScoreTolerance = 10

// MaxMemoryRequestMiB is the largest accepted Request.MemoryRequestMiB
// (1 TiB). It is an input sanity bound that catches unit mistakes such
// as bytes passed as MiB, not a claim about any GPU model.
const MaxMemoryRequestMiB = 1 << 20

// Rejection reasons. Each rejected candidate receives exactly one
// reason: the first failed check in the order documented on Filter.
const (
	ReasonInvalidIdentity       = "InvalidIdentity"
	ReasonDuplicateGPU          = "DuplicateGPU"
	ReasonConflictingGPUNode    = "ConflictingGPUNode"
	ReasonMissingTelemetry      = "MissingTelemetry"
	ReasonInvalidTelemetry      = "InvalidTelemetry"
	ReasonFutureTelemetry       = "FutureTelemetry"
	ReasonStaleTelemetry        = "StaleTelemetry"
	ReasonTemperatureExceeded   = "TemperatureExceeded"
	ReasonUtilizationExceeded   = "UtilizationExceeded"
	ReasonUnknownMemoryCapacity = "UnknownMemoryCapacity"
	ReasonInvalidClaim          = "InvalidClaim"
	ReasonInsufficientMemory    = "InsufficientMemory"
)

// ErrInvalidRequest is wrapped by every Request validation error.
var ErrInvalidRequest = errors.New("invalid scheduling request")

// Validate reports whether the request limits are usable.
//
// MaxTemperatureCelsius must be finite and within [1, 120].
// MaxUtilizationPercent must be finite and within (0, 100].
// MaxTelemetryAge must be positive.
// ScoreTolerance must be finite and within [0, 10], and a non-zero
// tolerance requires a non-empty TieBreakKey: without a key every
// tolerance tie would go to the lexically first GPU.
// MemoryRequestMiB must be finite and within [0, MaxMemoryRequestMiB].
// CurrentPlacement is either zero or names both a Node and a GPU, each
// without leading or trailing whitespace. A placement that matches no
// candidate is valid: the GPU may be gone from the snapshot.
func (r Request) Validate() error {
	if math.IsNaN(r.MaxTemperatureCelsius) ||
		math.IsInf(r.MaxTemperatureCelsius, 0) ||
		r.MaxTemperatureCelsius < MinTemperatureLimitCelsius ||
		r.MaxTemperatureCelsius > MaxTemperatureLimitCelsius {
		return fmt.Errorf(
			"%w: MaxTemperatureCelsius must be within [%d, %d], got %v",
			ErrInvalidRequest,
			MinTemperatureLimitCelsius,
			MaxTemperatureLimitCelsius,
			r.MaxTemperatureCelsius,
		)
	}

	if math.IsNaN(r.MaxUtilizationPercent) ||
		math.IsInf(r.MaxUtilizationPercent, 0) ||
		r.MaxUtilizationPercent <= 0 ||
		r.MaxUtilizationPercent > 100 {
		return fmt.Errorf(
			"%w: MaxUtilizationPercent must be within (0, 100], got %v",
			ErrInvalidRequest,
			r.MaxUtilizationPercent,
		)
	}

	if r.MaxTelemetryAge <= 0 {
		return fmt.Errorf(
			"%w: MaxTelemetryAge must be positive, got %v",
			ErrInvalidRequest,
			r.MaxTelemetryAge,
		)
	}

	if math.IsNaN(r.ScoreTolerance) ||
		math.IsInf(r.ScoreTolerance, 0) ||
		r.ScoreTolerance < 0 ||
		r.ScoreTolerance > MaxScoreTolerance {
		return fmt.Errorf(
			"%w: ScoreTolerance must be within [0, %d], got %v",
			ErrInvalidRequest,
			MaxScoreTolerance,
			r.ScoreTolerance,
		)
	}

	if r.ScoreTolerance > 0 && r.TieBreakKey == "" {
		return fmt.Errorf(
			"%w: ScoreTolerance %v requires a TieBreakKey",
			ErrInvalidRequest,
			r.ScoreTolerance,
		)
	}

	if math.IsNaN(r.MemoryRequestMiB) ||
		math.IsInf(r.MemoryRequestMiB, 0) ||
		r.MemoryRequestMiB < 0 ||
		r.MemoryRequestMiB > MaxMemoryRequestMiB {
		return fmt.Errorf(
			"%w: MemoryRequestMiB must be within [0, %d], got %v",
			ErrInvalidRequest,
			MaxMemoryRequestMiB,
			r.MemoryRequestMiB,
		)
	}

	if p := r.CurrentPlacement; !p.IsZero() && (!validName(p.NodeName) || !validName(p.GPUUUID)) {
		return fmt.Errorf(
			"%w: CurrentPlacement needs a Node name and a GPU UUID without surrounding whitespace, got %q/%q",
			ErrInvalidRequest,
			p.NodeName,
			p.GPUUUID,
		)
	}

	return nil
}

// FilterResult splits candidates into eligible and rejected sets.
// Both slices are sorted by NodeName, then GPUUUID.
type FilterResult struct {
	Eligible   []Candidate
	Rejections []Rejection
}

// Filter removes candidates that cannot safely receive the workload.
//
// It fails closed: missing, invalid, stale or future-dated telemetry
// is rejected, never treated as healthy or idle. Checks run in order:
//
//  1. Identity: NodeName and GPUUUID are non-empty and have no
//     leading or trailing whitespace. Padded names are rejected, not
//     trimmed, because a trimmed name may refer to another object.
//  2. Uniqueness: every copy of a duplicated (NodeName, GPUUUID)
//     is rejected, because conflicting snapshots cannot be trusted.
//     Identical copies are rejected too.
//  3. One Node per GPU: a GPU UUID identifies one physical GPU, so a
//     UUID reported by two or more different Nodes is rejected on
//     every one of them (ConflictingGPUNode). Telemetry cannot tell
//     which Node really holds the GPU. UUIDs are compared exactly.
//     Copies already rejected by step 2 keep DuplicateGPU.
//  4. Required readings: temperature and utilization are present.
//  5. Validity: telemetry.Sample.Validate passes (finite values,
//     physical ranges, non-zero timestamps).
//  6. Freshness: each required reading, and the peak temperature
//     reading when present, has 0 <= now-ObservedAt <= MaxTelemetryAge.
//  7. Limits: temperature <= MaxTemperatureCelsius and utilization
//     <= MaxUtilizationPercent. Values equal to a limit pass. When a
//     peak temperature reading is present (a smoothed sample), it must
//     also be within the limit, so a spike inside the window rejects
//     the GPU even when the average is below the limit. The score
//     always uses the temperature reading.
//
// Only when MemoryRequestMiB > 0, the free memory reading decides
// admission:
//
//  8. Present, else UnknownMemoryCapacity. Unknown capacity is never
//     treated as enough.
//  9. Not future-dated (FutureTelemetry).
//  10. Not older than MaxTelemetryAge (StaleTelemetry).
//  11. Candidate.ClaimedMiB is finite and >= 0, else InvalidClaim. A
//     bad claim value rejects only its GPU and never admits it.
//  12. MemoryFreeMiB - ClaimedMiB >= MemoryRequestMiB, else
//     InsufficientMemory. Equality passes; values are compared exactly.
//
// Steps 2 and 3 count only candidates that pass step 1. Memory
// readings are otherwise optional: when present they must pass
// step 5. MemoryUsedMiB and MemoryReservedMiB never decide eligibility,
// so a stale used reading is ignored, and used memory is never
// interpreted as free capacity. An invalid request returns an error;
// an empty candidate list returns an empty result. The input slice is
// not modified.
func Filter(
	candidates []Candidate,
	request Request,
	now time.Time,
) (FilterResult, error) {
	if err := request.Validate(); err != nil {
		return FilterResult{}, err
	}

	ids := countIdentities(candidates)

	var result FilterResult
	for _, c := range candidates {
		reason := rejectReason(c, ids.conflict(c.Sample), request, now)

		if reason != "" {
			result.Rejections = append(result.Rejections, Rejection{
				NodeName: c.Sample.NodeName,
				GPUUUID:  c.Sample.GPUUUID,
				Reason:   reason,
			})
			continue
		}
		result.Eligible = append(result.Eligible, c)
	}

	slices.SortStableFunc(result.Eligible, compareCandidates)
	slices.SortStableFunc(result.Rejections, func(a, b Rejection) int {
		return cmp.Or(
			cmp.Compare(a.NodeName, b.NodeName),
			cmp.Compare(a.GPUUUID, b.GPUUUID),
			cmp.Compare(a.Reason, b.Reason),
		)
	})

	return result, nil
}

// identityCounts records how often each GPU identity occurs.
type identityCounts struct {
	copies map[gpuIdentity]int
	nodes  map[string]map[string]struct{}
}

type gpuIdentity struct{ node, gpu string }

// countIdentities counts copies per (NodeName, GPUUUID) and distinct
// Nodes per GPUUUID, skipping candidates with an invalid identity.
func countIdentities(candidates []Candidate) identityCounts {
	ids := identityCounts{
		copies: make(map[gpuIdentity]int, len(candidates)),
		nodes:  make(map[string]map[string]struct{}, len(candidates)),
	}
	for _, c := range candidates {
		s := c.Sample
		if !validIdentity(s) {
			continue
		}
		ids.copies[gpuIdentity{s.NodeName, s.GPUUUID}]++
		if ids.nodes[s.GPUUUID] == nil {
			ids.nodes[s.GPUUUID] = map[string]struct{}{}
		}
		ids.nodes[s.GPUUUID][s.NodeName] = struct{}{}
	}
	return ids
}

// conflict returns the identity reason for s (Filter steps 2 and 3),
// or "" when s is the only sample for its GPU.
func (ids identityCounts) conflict(s telemetry.Sample) string {
	if ids.copies[gpuIdentity{s.NodeName, s.GPUUUID}] > 1 {
		return ReasonDuplicateGPU
	}
	if len(ids.nodes[s.GPUUUID]) > 1 {
		return ReasonConflictingGPUNode
	}
	return ""
}

// validIdentity applies Filter step 1.
func validIdentity(s telemetry.Sample) bool {
	return validName(s.NodeName) && validName(s.GPUUUID)
}

func validName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name
}

// rejectReason returns the first failed check, or "" when eligible.
// conflict is the identity reason from identityCounts.conflict.
func rejectReason(
	c Candidate,
	conflict string,
	request Request,
	now time.Time,
) string {
	s := c.Sample
	if !validIdentity(s) {
		return ReasonInvalidIdentity
	}

	if conflict != "" {
		return conflict
	}

	if s.TemperatureCelsius == nil || s.UtilizationPercent == nil {
		return ReasonMissingTelemetry
	}

	if err := s.Validate(); err != nil {
		return ReasonInvalidTelemetry
	}

	for _, r := range []*telemetry.Reading{
		s.TemperatureCelsius,
		s.UtilizationPercent,
		s.PeakTemperatureCelsius,
	} {
		if r == nil {
			continue // only the optional peak reading can be nil here
		}
		age := now.Sub(r.ObservedAt)
		if age < 0 {
			return ReasonFutureTelemetry
		}
		if age > request.MaxTelemetryAge {
			return ReasonStaleTelemetry
		}
	}

	if s.TemperatureCelsius.Value > request.MaxTemperatureCelsius ||
		(s.PeakTemperatureCelsius != nil &&
			s.PeakTemperatureCelsius.Value > request.MaxTemperatureCelsius) {
		return ReasonTemperatureExceeded
	}
	if s.UtilizationPercent.Value > request.MaxUtilizationPercent {
		return ReasonUtilizationExceeded
	}

	if request.MemoryRequestMiB > 0 {
		return memoryRejectReason(s.MemoryFreeMiB, c.ClaimedMiB, request, now)
	}

	return ""
}

// memoryRejectReason applies Filter steps 8–12 to the free memory
// reading and the memory already claimed on the GPU.
func memoryRejectReason(
	free *telemetry.Reading,
	claimed float64,
	request Request,
	now time.Time,
) string {
	if free == nil {
		return ReasonUnknownMemoryCapacity
	}

	age := now.Sub(free.ObservedAt)
	if age < 0 {
		return ReasonFutureTelemetry
	}
	if age > request.MaxTelemetryAge {
		return ReasonStaleTelemetry
	}

	if math.IsNaN(claimed) || math.IsInf(claimed, 0) || claimed < 0 {
		return ReasonInvalidClaim
	}
	if free.Value-claimed < request.MemoryRequestMiB {
		return ReasonInsufficientMemory
	}
	return ""
}

// compareCandidates orders candidates by NodeName, then GPUUUID.
func compareCandidates(a, b Candidate) int {
	return cmp.Or(
		cmp.Compare(a.Sample.NodeName, b.Sample.NodeName),
		cmp.Compare(a.Sample.GPUUUID, b.Sample.GPUUUID),
	)
}
