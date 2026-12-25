package scheduling

import (
	"fmt"
	"slices"
	"testing"
)

func withCurrent(req Request, node, uuid string) Request {
	req.CurrentPlacement = Placement{NodeName: node, GPUUUID: uuid}
	return req
}

func TestSelectCurrentPlacement(t *testing.T) {
	const nodeC = "node-c"
	cs := []Candidate{
		gpu(nodeA, gpu1, 40, 20),          // 86
		gpu(nodeB, gpuB1, 40, 21),         // 85.3
		gpu(nodeC, gpuC1, 40, 50),         // 65
		gpu("node-d", "GPU-d1", 85, 0),    // TemperatureExceeded
		gpu("node-e", "GPU-e1", 40, 20),   // 86, ties node-a
		gpu("node-f", "GPU-f1", 40, 22.5), // 84.25
	}

	tests := []struct {
		name        string
		req         Request
		wantNode    string
		wantScore   float64
		wantCurrent bool
	}{
		{
			name:     "no placement keeps the normal winner",
			req:      validRequest(),
			wantNode: nodeA, wantScore: 86,
		},
		{
			name:     "current GPU in an exact tie is kept",
			req:      withCurrent(validRequest(), "node-e", "GPU-e1"),
			wantNode: "node-e", wantScore: 86, wantCurrent: true,
		},
		{
			name:     "current GPU below the best without tolerance is not kept",
			req:      withCurrent(validRequest(), nodeB, gpuB1),
			wantNode: nodeA, wantScore: 86,
		},
		{
			name:     "current GPU inside the tolerance is kept",
			req:      withCurrent(keyedRequest(testKey, 2), "node-f", "GPU-f1"),
			wantNode: "node-f", wantScore: 84.25, wantCurrent: true,
		},
		{
			name:     "current GPU outside the tolerance is not kept",
			req:      withCurrent(keyedRequest(testKey, 2), nodeC, gpuC1),
			wantNode: "", wantScore: 0,
		},
		{
			name:     "rejected current GPU is never kept",
			req:      withCurrent(keyedRequest(testKey, 10), "node-d", "GPU-d1"),
			wantNode: "", wantScore: 0,
		},
		{
			name:     "current GPU missing from the snapshot",
			req:      withCurrent(validRequest(), "node-gone", "GPU-gone"),
			wantNode: nodeA, wantScore: 86,
		},
		{
			name:     "same UUID on another Node does not match",
			req:      withCurrent(validRequest(), nodeB, "GPU-e1"),
			wantNode: nodeA, wantScore: 86,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewEngine().Select(cs, tt.req, testNow)
			if err != nil {
				t.Fatal(err)
			}
			// Without a placement the winner is the plain engine's.
			plain := tt.req
			plain.CurrentPlacement = Placement{}
			normal, err := NewEngine().Select(cs, plain, testNow)
			if err != nil {
				t.Fatal(err)
			}
			wantNode, wantScore := tt.wantNode, tt.wantScore
			if wantNode == "" {
				wantNode, wantScore = normal.SelectedNode, normal.Score
			}

			if !got.Found || got.SelectedNode != wantNode || got.Score != wantScore {
				t.Fatalf("Select() = %s (%v), want %s (%v)", got.SelectedNode, got.Score, wantNode, wantScore)
			}
			if got.Ranking[0].Current != tt.wantCurrent {
				t.Fatalf("Ranking[0].Current = %v, want %v", got.Ranking[0].Current, tt.wantCurrent)
			}
			if !slices.Equal(got.Rejections, normal.Rejections) {
				t.Fatalf("placement changed rejections: %v, want %v", got.Rejections, normal.Rejections)
			}
			// Scores and the top group never change, only the order.
			scores := func(d Decision) map[string]string {
				m := map[string]string{}
				for _, r := range d.Ranking {
					m[r.Candidate.Sample.NodeName] = fmt.Sprintf("%v/%v", r.Score, r.TopGroup)
				}
				return m
			}
			if fmt.Sprint(scores(got)) != fmt.Sprint(scores(normal)) {
				t.Fatalf("placement changed scores: %v, want %v", scores(got), scores(normal))
			}
		})
	}
}

func TestRankCurrentPlacementOnlyMovesInsideTopGroup(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 20),     // 86
		gpu(nodeB, gpuB1, 40, 30),    // 79
		gpu("node-c", gpuC1, 40, 40), // 72
	}
	got := Rank(eligible, withCurrent(validRequest(), "node-c", gpuC1))
	want := []string{nodeA + "/" + gpu1, nodeB + "/" + gpuB1, "node-c/" + gpuC1}
	if ids := rankedIDs(got); !slices.Equal(ids, want) {
		t.Fatalf("Rank() = %v, want %v: outside the top group order is by score", ids, want)
	}
	if !got[2].Current || got[0].Current || got[1].Current {
		t.Fatalf("Current flags = %v/%v/%v, want only node-c", got[0].Current, got[1].Current, got[2].Current)
	}
}

func TestRankCurrentPlacementOrderIndependent(t *testing.T) {
	eligible := []Candidate{
		gpu(nodeA, gpu1, 40, 20),
		gpu(nodeB, gpuB1, 40, 20),
		gpu("node-c", gpuC1, 40, 21),
		gpu("node-d", "GPU-d1", 40, 50),
		gpu("node-e", "GPU-e1", 40, 20),
	}
	req := withCurrent(keyedRequest(testKey, 1), "node-c", gpuC1)
	want := rankedIDs(Rank(eligible, req))
	if want[0] != "node-c/GPU-c1" {
		t.Fatalf("Rank()[0] = %s, want the current placement", want[0])
	}
	forEachPermutation(eligible, func(perm []Candidate) {
		if got := rankedIDs(Rank(perm, req)); !slices.Equal(got, want) {
			t.Fatalf("Rank() = %v, want %v", got, want)
		}
	})
}

// TestSelectRankingMatchesFilterAndRank is the consistency check the
// simulation runner used to make on every report: the engine's ranking
// is Rank over Filter's eligible set, and its winner is the first entry.
func TestSelectRankingMatchesFilterAndRank(t *testing.T) {
	cs := []Candidate{
		gpu(nodeB, gpuB1, 40, 21),
		gpu(nodeA, gpu1, 40, 20),
		gpu("node-c", gpuC1, 95, 0),
		gpu("node-d", "GPU-d1", 40, 20),
	}
	requests := []Request{
		validRequest(),
		keyedRequest(testKey, 3),
		withCurrent(keyedRequest(testKey, 3), nodeB, gpuB1),
	}
	for _, req := range requests {
		d, err := NewEngine().Select(cs, req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		filtered, err := Filter(cs, req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		want := Rank(filtered.Eligible, req)
		if !slices.Equal(rankedIDs(d.Ranking), rankedIDs(want)) {
			t.Fatalf("Ranking = %v, want %v", rankedIDs(d.Ranking), rankedIDs(want))
		}
		top := d.Ranking[0].Candidate.Sample
		if d.SelectedNode != top.NodeName || d.SelectedGPU != top.GPUUUID || d.Score != d.Ranking[0].Score {
			t.Fatalf("selected %s/%s, ranking starts with %s/%s", d.SelectedNode, d.SelectedGPU, top.NodeName, top.GPUUUID)
		}
		if !slices.Equal(d.Rejections, filtered.Rejections) {
			t.Fatalf("Rejections = %v, want Filter's %v", d.Rejections, filtered.Rejections)
		}
	}
}

func TestSelectNothingEligibleHasEmptyRanking(t *testing.T) {
	d, err := NewEngine().Select([]Candidate{gpu(nodeA, gpu1, 95, 0)}, validRequest(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if d.Found || d.Ranking == nil || len(d.Ranking) != 0 {
		t.Fatalf("Select() = Found %v, Ranking %#v, want not found with an empty ranking", d.Found, d.Ranking)
	}
}
