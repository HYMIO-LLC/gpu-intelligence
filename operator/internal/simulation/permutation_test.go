package simulation

import (
	"bytes"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// reportShuffles is the number of seeded permutations per fixture for
// the Runner-level order test.
const reportShuffles = 200

// flatten returns a copy of f where every GPU is its own Node entry,
// in the given order. Fixtures may repeat Node names, so this keeps
// the same candidates while allowing any interleaving across Nodes.
func flatten(f Fixture, order []int) Fixture {
	type entry struct {
		node string
		gpu  GPU
	}
	var entries []entry
	for _, n := range f.Nodes {
		for _, g := range n.GPUs {
			entries = append(entries, entry{n.Name, g})
		}
	}

	out := f
	out.Nodes = make([]Node, 0, len(entries))
	for _, i := range order {
		out.Nodes = append(out.Nodes, Node{Name: entries[i].node, GPUs: []GPU{entries[i].gpu}})
	}
	return out
}

func identity(n int) []int {
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	return order
}

func renderText(t *testing.T, r Report) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := WriteText(&b, r); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestRunInputOrderIndependent checks that the whole report, not only
// the Decision, is identical for any order of candidates, including
// orders that interleave Nodes and separate duplicate copies.
func TestRunInputOrderIndependent(t *testing.T) {
	for i, f := range loadBundledFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			want := runFixture(t, f)
			wantText := renderText(t, want)

			n := len(f.Candidates())
			reversed := identity(n)
			slices.Reverse(reversed)
			orders := make([][]int, 0, 2+reportShuffles)
			orders = append(orders, identity(n), reversed)

			rng := rand.New(rand.NewPCG(uint64(i), 11))
			for range reportShuffles {
				order := identity(n)
				rng.Shuffle(n, func(a, b int) { order[a], order[b] = order[b], order[a] })
				orders = append(orders, order)
			}

			for _, order := range orders {
				got := runFixture(t, flatten(f, order))
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("order %v: report differs\ngot  %+v\nwant %+v", order, got, want)
				}
				if text := renderText(t, got); !bytes.Equal(text, wantText) {
					t.Fatalf("order %v: text report differs:\n%s", order, text)
				}
			}
		})
	}
}

// TestDuplicateConflictsAllPermutations evaluates every ordering of the
// duplicate-sample Node in conflicting-samples: identical copies,
// fresh/stale copies, a triplicate with a missing reading and one
// clean GPU (8 samples, 40,320 orders).
func TestDuplicateConflictsAllPermutations(t *testing.T) {
	f, err := Load(filepath.Join("testdata", "fixtures", "conflicting-samples.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.Nodes = f.Nodes[:1] // dup-node-1, first entry
	f.Expect = Outcome{Found: true, SelectedNode: "dup-node-1", SelectedGPU: "GPU-1d", Score: 53.25}
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}

	want := runFixture(t, f)
	if !want.Expectation.Passed || len(want.Rejected) != 7 || want.Reasons[scheduling.ReasonDuplicateGPU] != 7 {
		t.Fatalf("baseline report = %+v", want)
	}

	count := 0
	forEachOrder(len(f.Nodes[0].GPUs), func(order []int) {
		count++
		if got := runFixture(t, flatten(f, order)); !reflect.DeepEqual(got, want) {
			t.Fatalf("order %v: report differs\ngot  %+v\nwant %+v", order, got, want)
		}
	})
	if count != 40320 {
		t.Fatalf("checked %d orders, want 40320", count)
	}
}

// forEachOrder calls fn with every permutation of 0..n-1 (Heap's
// algorithm). fn must not keep the slice.
func forEachOrder(n int, fn func([]int)) {
	a := identity(n)
	var generate func(k int)
	generate = func(k int) {
		if k <= 1 {
			fn(a)
			return
		}
		for i := range k - 1 {
			generate(k - 1)
			if k%2 == 0 {
				a[i], a[k-1] = a[k-1], a[i]
			} else {
				a[0], a[k-1] = a[k-1], a[0]
			}
		}
		generate(k - 1)
	}
	generate(n)
}
