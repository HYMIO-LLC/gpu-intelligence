package scheduling

import (
	"fmt"
	"math"
	"slices"
	"testing"
)

func rankedIDs(rs []Ranked) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Candidate.Sample.NodeName+"/"+r.Candidate.Sample.GPUUUID)
	}
	return out
}

func keyedRequest(key string, tolerance float64) Request {
	req := validRequest()
	req.TieBreakKey = key
	req.ScoreTolerance = tolerance
	return req
}

func TestRankEmptyInput(t *testing.T) {
	got := Rank(nil, validRequest())
	if got == nil || len(got) != 0 {
		t.Fatalf("Rank(nil) = %#v, want empty non-nil slice", got)
	}
}

func TestRankWithoutKeyOrdersByScoreThenName(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeB, gpu1, 60, 50),    // 65
		gpu(nodeA, "GPU-2", 70, 0),  // 85
		gpu(nodeA, gpu1, 60, 50),    // 65
		gpu("node-c", gpu1, 40, 15), // 89.5
	}

	got := Rank(eligible, validRequest())
	want := []string{"node-c/GPU-1", "node-a/GPU-2", "node-a/GPU-1", "node-b/GPU-1"}
	if ids := rankedIDs(got); !slices.Equal(ids, want) {
		t.Fatalf("Rank() order = %v, want %v", ids, want)
	}
	for i, r := range got {
		if wantTop := i == 0; r.TopGroup != wantTop {
			t.Fatalf("Rank()[%d].TopGroup = %v, want %v", i, r.TopGroup, wantTop)
		}
	}
}

func TestRankTiesAtBestAreTopGroup(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeB, gpu1, 60, 50),
		gpu(nodeA, gpu1, 60, 50),
		gpu("node-c", gpu1, 60, 60),
	}

	got := Rank(eligible, validRequest())
	tops := 0
	for _, r := range got {
		if r.TopGroup {
			tops++
		}
	}
	if tops != 2 || !got[0].TopGroup || !got[1].TopGroup || got[2].TopGroup {
		t.Fatalf("Rank() top group = %v, want the two GPUs tied at the best score", got)
	}
}

func TestRankToleranceTopGroupFirstInHashOrder(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 20),    // 86
		gpu(nodeB, gpu1, 40, 22),    // 84.6
		gpu("node-c", gpu1, 40, 23), // 83.9, exactly best − 2.1
		gpu("node-d", gpu1, 40, 24), // 83.2, outside
		gpu("node-e", gpu1, 40, 40), // 72, outside
	}
	req := keyedRequest(testKey, 2.1)

	got := Rank(eligible, req)
	if len(got) != len(eligible) {
		t.Fatalf("Rank() returned %d entries, want %d", len(got), len(eligible))
	}

	top := got[:3]
	for _, r := range top {
		if !r.TopGroup {
			t.Fatalf("Rank() top group = %v, want node-a, node-b and node-c", rankedIDs(got))
		}
	}
	if !slices.IsSortedFunc(top, func(a, b Ranked) int {
		return compareUint64(tieBreakHash(testKey, a.Candidate), tieBreakHash(testKey, b.Candidate))
	}) {
		t.Fatalf("top group %v is not in hash order", rankedIDs(top))
	}
	if rest := rankedIDs(got[3:]); !slices.Equal(rest, []string{"node-d/GPU-1", "node-e/GPU-1"}) {
		t.Fatalf("Rank() rest = %v, want node-d then node-e by score", rest)
	}
	for _, r := range got[3:] {
		if r.TopGroup {
			t.Fatalf("%v is outside the tolerance but marked TopGroup", rankedIDs([]Ranked{r}))
		}
	}
}

func compareUint64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func TestRankToleranceBoundary(t *testing.T) {
	// 97.9 − 2.1 is 95.80000000000001 in float64, just above the
	// 95.8 that 6 % at 40 °C scores. The threshold is rounded to the
	// score grid, so a GPU exactly 2.1 points behind stays in.
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 3),            // 97.9
		gpu(nodeB, gpu1, 40, 6),            // 95.8, on the boundary
		gpu("node-c", gpu1, 40, 6.0000015), // 95.799999, just outside
	}

	got := Rank(eligible, keyedRequest(testKey, 2.1))
	in := map[string]bool{}
	for _, r := range got {
		in[r.Candidate.Sample.NodeName] = r.TopGroup
	}
	if !in[nodeA] || !in[nodeB] || in["node-c"] {
		t.Fatalf("TopGroup = %v, want node-a and node-b only", in)
	}
}

func TestRankKeyIsDeterministicAndOrderIndependent(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 20),
		gpu(nodeB, gpu1, 40, 20),
		gpu("node-c", gpu1, 40, 21),
		gpu("node-d", gpu1, 40, 50),
		gpu("node-e", gpu1, 40, 20),
	}
	req := keyedRequest(testKey, 1)
	want := rankedIDs(Rank(eligible, req))

	count := 0
	forEachPermutation(eligible, func(perm []Candidate) {
		count++
		if got := rankedIDs(Rank(perm, req)); !slices.Equal(got, want) {
			t.Fatalf("permutation %d: Rank() = %v, want %v", count, got, want)
		}
	})
	if count != 120 {
		t.Fatalf("checked %d permutations, want 120", count)
	}
}

func TestRankDoesNotModifyInput(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeB, gpu1, 60, 50),
		gpu(nodeA, gpu1, 40, 20),
	}
	before := rankedIDs([]Ranked{{Candidate: eligible[0]}, {Candidate: eligible[1]}})

	Rank(eligible, keyedRequest(testKey, 5))
	after := rankedIDs([]Ranked{{Candidate: eligible[0]}, {Candidate: eligible[1]}})
	if !slices.Equal(before, after) {
		t.Fatalf("input order changed from %v to %v", before, after)
	}
}

func TestRankInvalidToleranceIsZero(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 20), // 86
		gpu(nodeB, gpu1, 40, 21), // 85.3
	}
	for _, tolerance := range []float64{-1, math.NaN(), math.Inf(1)} {
		got := Rank(eligible, keyedRequest(testKey, tolerance))
		if !got[0].TopGroup || got[1].TopGroup || got[0].Candidate.Sample.NodeName != nodeA {
			t.Fatalf("tolerance %v: Rank() = %v, want only node-a in the top group",
				tolerance, rankedIDs(got))
		}
	}
}

// TestTieBreakHashIsStable pins the hash so that a change to the byte
// layout or the hash function is a visible contract change.
func TestTieBreakHashIsStable(t *testing.T) {
	c := gpu(nodeA, gpu1, 0, 0)
	if got, want := tieBreakHash(testKey, c), uint64(0x3ad0534d1286ea10); got != want {
		t.Fatalf("tieBreakHash(%q, node-a/GPU-1) = %#x, want %#x", testKey, got, want)
	}
	if got := tieBreakHash("", c); got != 0 {
		t.Fatalf("tieBreakHash(\"\", ...) = %#x, want 0", got)
	}
	// The separator keeps ("ab", "c") and ("a", "bc") apart.
	x := gpu("ab", "c", 0, 0)
	y := gpu("a", "bc", 0, 0)
	if tieBreakHash(testKey, x) == tieBreakHash(testKey, y) {
		t.Fatal("identities differing only in the field boundary hash equal")
	}
}

// TestRankKeySpreadsTies checks that distinct keys spread wins evenly
// over tied GPUs, instead of always choosing the lexically first.
func TestRankKeySpreadsTies(t *testing.T) {
	const keys = 4000
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 0),
		gpu(nodeB, gpu1, 40, 0),
		gpu("node-c", gpu1, 40, 0),
		gpu("node-d", gpu1, 40, 0),
	}

	wins := map[string]int{}
	for i := range keys {
		req := keyedRequest(fmt.Sprintf("pod-%d", i), 0)
		wins[Rank(eligible, req)[0].Candidate.Sample.NodeName]++
	}
	for _, c := range eligible {
		share := float64(wins[c.Sample.NodeName]) / keys
		if share < 0.22 || share > 0.28 {
			t.Fatalf("win share = %v, want each Node within 25 %% ± 3 %%", wins)
		}
	}
}
