package simulation

import (
	"cmp"
	"math"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// scoreTolerance absorbs float rounding between hand-written expected
// scores and the engine. Ranking itself is exact inside the engine.
const scoreTolerance = 1e-9

// shufflesPerFixture is the number of seeded input permutations each
// bundled fixture is evaluated under.
const shufflesPerFixture = 200

func loadBundledFixtures(t *testing.T) []Fixture {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join("testdata", "fixtures", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no fixtures found in testdata/fixtures")
	}

	fixtures := make([]Fixture, 0, len(paths))
	for _, p := range paths {
		f, err := Load(p)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if want := strings.TrimSuffix(filepath.Base(p), ".json"); f.Name != want {
			t.Fatalf("%s: fixture name %q must match the file name %q", p, f.Name, want)
		}
		fixtures = append(fixtures, f)
	}
	return fixtures
}

// TestBundledFixtures checks every expectation written in each fixture
// against the real Filter and Select.
func TestBundledFixtures(t *testing.T) {
	for _, f := range loadBundledFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			candidates := f.Candidates()
			req := f.SchedulingRequest()

			var wantEligible []string
			wantScores := map[string]float64{}
			var wantRejections []scheduling.Rejection
			for _, n := range f.Nodes {
				for _, g := range n.GPUs {
					if g.Expect.Score != nil {
						id := n.Name + "/" + g.UUID
						wantEligible = append(wantEligible, id)
						wantScores[id] = *g.Expect.Score
						continue
					}
					wantRejections = append(wantRejections, scheduling.Rejection{
						NodeName: n.Name, GPUUUID: g.UUID, Reason: g.Expect.Reason,
					})
				}
			}
			slices.Sort(wantEligible)
			slices.SortFunc(wantRejections, compareRejections)

			filtered, err := scheduling.Filter(candidates, req, f.EvaluatedAt)
			if err != nil {
				t.Fatalf("Filter() unexpected error: %v", err)
			}

			var gotEligible []string
			for _, c := range filtered.Eligible {
				s := c.Sample
				id := s.NodeName + "/" + s.GPUUUID
				gotEligible = append(gotEligible, id)

				got := scheduling.Score(
					s.TemperatureCelsius.Value,
					s.UtilizationPercent.Value,
					req.MaxTemperatureCelsius,
				)
				if want, ok := wantScores[id]; ok && math.Abs(got-want) > scoreTolerance {
					t.Errorf("score(%s) = %v, want %v", id, got, want)
				}
			}
			if !slices.Equal(gotEligible, wantEligible) {
				t.Errorf("Eligible =\n%v\nwant\n%v", gotEligible, wantEligible)
			}
			if !slices.Equal(filtered.Rejections, wantRejections) {
				t.Errorf("Rejections =\n%+v\nwant\n%+v", filtered.Rejections, wantRejections)
			}

			got, err := scheduling.NewEngine().Select(candidates, req, f.EvaluatedAt)
			if err != nil {
				t.Fatalf("Select() unexpected error: %v", err)
			}
			want := f.Expect
			if got.Found != want.Found ||
				got.SelectedNode != want.SelectedNode ||
				got.SelectedGPU != want.SelectedGPU ||
				math.Abs(got.Score-want.Score) > scoreTolerance {
				t.Errorf("Select() = {Found:%v %s/%s Score:%v}, want {Found:%v %s/%s Score:%v}",
					got.Found, got.SelectedNode, got.SelectedGPU, got.Score,
					want.Found, want.SelectedNode, want.SelectedGPU, want.Score)
			}
			if !slices.Equal(got.Rejections, wantRejections) {
				t.Errorf("Decision.Rejections =\n%+v\nwant\n%+v", got.Rejections, wantRejections)
			}
		})
	}
}

// TestBundledFixturesInputOrderIndependent re-evaluates every fixture
// under seeded shuffles of its candidates.
func TestBundledFixturesInputOrderIndependent(t *testing.T) {
	engine := scheduling.NewEngine()

	for i, f := range loadBundledFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			req := f.SchedulingRequest()
			want, err := engine.Select(f.Candidates(), req, f.EvaluatedAt)
			if err != nil {
				t.Fatalf("Select() unexpected error: %v", err)
			}

			rng := rand.New(rand.NewPCG(uint64(i), 7))
			candidates := f.Candidates()
			for range shufflesPerFixture {
				rng.Shuffle(len(candidates), func(a, b int) {
					candidates[a], candidates[b] = candidates[b], candidates[a]
				})
				got, err := engine.Select(candidates, req, f.EvaluatedAt)
				if err != nil {
					t.Fatalf("Select() unexpected error: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("shuffled Select() = %+v, want %+v", got, want)
				}
			}
		})
	}
}

// TestBundledFixturesCoverage keeps the dataset honest: removing a
// fixture must not silently drop a scenario class.
func TestBundledFixturesCoverage(t *testing.T) {
	reasons := map[string]bool{}
	var (
		absoluteTime, futureAge, nonFinite bool
		missingMemory, ageAtLimit          bool
	)
	conflicts := map[string]bool{}
	decisions := map[string]bool{}

	for _, f := range loadBundledFixtures(t) {
		maxAge := f.Request.MaxTelemetryAge
		var top []float64
		gpus := 0

		for _, n := range f.Nodes {
			for _, g := range n.GPUs {
				gpus++
				if g.Expect.Reason != "" {
					reasons[g.Expect.Reason] = true
				} else {
					top = append(top, *g.Expect.Score)
					if g.MemoryUsedMiB == nil {
						missingMemory = true
					}
				}

				for _, r := range []*Reading{g.TemperatureCelsius, g.UtilizationPercent, g.MemoryUsedMiB} {
					if r == nil {
						continue
					}
					v := float64(*r.Value)
					nonFinite = nonFinite || math.IsNaN(v) || math.IsInf(v, 0)
					absoluteTime = absoluteTime || r.ObservedAt != nil
					futureAge = futureAge || (r.Age != nil && *r.Age < 0)
					ageAtLimit = ageAtLimit || (r.Age != nil && *r.Age == maxAge && g.Expect.Score != nil)
				}
			}
		}

		for name, ok := range conflictClasses(f) {
			conflicts[name] = conflicts[name] || ok
		}
		for name, ok := range decisionClasses(f, gpus, top) {
			decisions[name] = decisions[name] || ok
		}
	}

	for _, r := range knownReasons {
		if !reasons[r] {
			t.Errorf("no bundled fixture expects rejection reason %s", r)
		}
	}

	for name, covered := range map[string]bool{
		"absolute observedAt":       absoluteTime,
		"negative age":              futureAge,
		"NaN or Inf value":          nonFinite,
		"eligible without memory":   missingMemory,
		"eligible at the age limit": ageAtLimit,
	} {
		if !covered {
			t.Errorf("no bundled fixture covers: %s", name)
		}
	}
	for _, name := range []string{
		"Found=false",
		"empty cluster",
		"single Node",
		"six or more Nodes",
		"exact tie for the top score",
		"keyed tie-break",
		"tolerance selects below best",
	} {
		if !decisions[name] {
			t.Errorf("no bundled fixture covers: %s", name)
		}
	}
	for _, name := range []string{
		"identical duplicate copies",
		"conflicting duplicate copies",
		"three or more copies",
		"same UUID on two Nodes",
		"repeated Node entry",
		"eligible with readings 1m+ apart",
	} {
		if !conflicts[name] {
			t.Errorf("no bundled fixture covers conflict: %s", name)
		}
	}
}

// decisionClasses reports which cluster-shape and decision cases f
// contains. gpus is the number of GPU entries and top the expected
// eligible scores.
func decisionClasses(f Fixture, gpus int, top []float64) map[string]bool {
	slices.SortFunc(top, func(a, b float64) int { return cmp.Compare(b, a) })
	tie := len(top) >= 2 && top[0] == top[1]
	return map[string]bool{
		"Found=false":                  !f.Expect.Found,
		"empty cluster":                gpus == 0,
		"single Node":                  len(f.Nodes) == 1,
		"six or more Nodes":            len(f.Nodes) >= 6,
		"exact tie for the top score":  tie,
		"keyed tie-break":              tie && f.Request.TieBreakKey != "",
		"tolerance selects below best": f.Expect.Found && f.Expect.Score < top[0],
	}
}

// conflictClasses reports which Week 7 Day 3 conflict cases f contains.
func conflictClasses(f Fixture) map[string]bool {
	type gpuKey struct{ node, gpu string }
	copies := map[gpuKey][]GPU{}
	nodesByUUID := map[string]map[string]bool{}
	nodeEntries := map[string]int{}
	classes := map[string]bool{}

	for _, n := range f.Nodes {
		nodeEntries[n.Name]++
		for _, g := range n.GPUs {
			k := gpuKey{n.Name, g.UUID}
			copies[k] = append(copies[k], g)
			if nodesByUUID[g.UUID] == nil {
				nodesByUUID[g.UUID] = map[string]bool{}
			}
			nodesByUUID[g.UUID][n.Name] = true

			if g.Expect.Score != nil && g.TemperatureCelsius != nil && g.UtilizationPercent != nil &&
				g.TemperatureCelsius.Age != nil && g.UtilizationPercent.Age != nil {
				skew := *g.TemperatureCelsius.Age - *g.UtilizationPercent.Age
				if skew < 0 {
					skew = -skew
				}
				classes["eligible with readings 1m+ apart"] = classes["eligible with readings 1m+ apart"] ||
					skew >= Duration(time.Minute)
			}
		}
	}

	for k, gs := range copies {
		if k.node == "" || k.gpu == "" || len(gs) < 2 {
			continue
		}
		classes["three or more copies"] = classes["three or more copies"] || len(gs) >= 3
		identical := true
		for _, g := range gs[1:] {
			a, b := g, gs[0]
			a.Note, b.Note = "", ""
			identical = identical && reflect.DeepEqual(a, b)
		}
		if identical {
			classes["identical duplicate copies"] = true
		} else {
			classes["conflicting duplicate copies"] = true
		}
	}
	for uuid, nodes := range nodesByUUID {
		if uuid != "" && len(nodes) >= 2 {
			classes["same UUID on two Nodes"] = true
		}
	}
	for name, n := range nodeEntries {
		classes["repeated Node entry"] = classes["repeated Node entry"] || (name != "" && n >= 2)
	}
	return classes
}

func compareRejections(a, b scheduling.Rejection) int {
	return cmp.Or(
		cmp.Compare(a.NodeName, b.NodeName),
		cmp.Compare(a.GPUUUID, b.GPUUUID),
		cmp.Compare(a.Reason, b.Reason),
	)
}
