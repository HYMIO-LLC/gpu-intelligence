package scheduling

import (
	"cmp"
	"hash/fnv"
	"slices"
)

// Rank orders eligible candidates by preference. The first entry is
// the engine's selection.
//
// The top group holds every candidate whose score is at least
// best − request.ScoreTolerance, compared at the 1e-6 score
// resolution. It comes first, in tie-break order regardless of score.
// The remaining candidates follow by score descending, then
// tie-break order.
//
// Tie-break order:
//
//  0. Inside the top group only, the request's CurrentPlacement
//     first. Outside the top group it has no effect.
//  1. With a non-empty TieBreakKey, FNV-1a 64 of
//     key ‖ 0x00 ‖ NodeName ‖ 0x00 ‖ GPUUUID, ascending.
//  2. NodeName ascending.
//  3. GPUUUID ascending.
//
// The hash depends only on the key and the GPU identity, never on
// input position, so the result does not depend on input order. It is
// not cryptographic: a caller choosing the key can steer the choice
// among GPUs in the top group, but cannot bypass Filter or scoring.
//
// eligible is expected to come from Filter. Rank does not validate the
// request; a negative or non-finite tolerance is treated as zero. The
// input slice is not modified. An empty input returns an empty result.
func Rank(eligible []Candidate, request Request) []Ranked {
	type entry struct {
		ranked Ranked
		hash   uint64
	}

	entries := make([]entry, 0, len(eligible))
	for _, c := range eligible {
		entries = append(entries, entry{
			ranked: Ranked{
				Candidate: c,
				Score:     scoreCandidate(c, request),
				Current:   request.CurrentPlacement.matches(c),
			},
			hash: tieBreakHash(request.TieBreakKey, c),
		})
	}
	if len(entries) == 0 {
		return []Ranked{}
	}

	best := entries[0].ranked.Score
	for _, e := range entries[1:] {
		best = max(best, e.ranked.Score)
	}
	tolerance := request.ScoreTolerance
	if !isFinite(tolerance) || tolerance < 0 {
		tolerance = 0
	}
	threshold := roundScore(best - tolerance)
	for i := range entries {
		entries[i].ranked.TopGroup = entries[i].ranked.Score >= threshold
	}

	slices.SortStableFunc(entries, func(a, b entry) int {
		if a.ranked.TopGroup != b.ranked.TopGroup {
			if a.ranked.TopGroup {
				return -1
			}
			return 1
		}
		byScore, current := 0, 0
		if a.ranked.TopGroup {
			current = compareCurrent(a.ranked.Current, b.ranked.Current)
		} else {
			byScore = cmp.Compare(b.ranked.Score, a.ranked.Score)
		}
		return cmp.Or(
			current,
			byScore,
			cmp.Compare(a.hash, b.hash),
			compareCandidates(a.ranked.Candidate, b.ranked.Candidate),
		)
	})

	ranked := make([]Ranked, 0, len(entries))
	for _, e := range entries {
		ranked = append(ranked, e.ranked)
	}
	return ranked
}

// compareCurrent orders the current placement first.
func compareCurrent(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

// tieBreakHash returns the keyed tie-break hash, or 0 for an empty key
// so that ordering falls through to NodeName and GPUUUID.
func tieBreakHash(key string, c Candidate) uint64 {
	if key == "" {
		return 0
	}
	h := fnv.New64a()
	// Writes to an FNV hash never fail.
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(c.Sample.NodeName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(c.Sample.GPUUUID))
	return h.Sum64()
}
