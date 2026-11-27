package simulation

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// Week 7 Day 5 bias and stability analysis. These tests measure the
// Phase 1 heuristic and pin the numbers quoted in the design doc in
// testdata/reports/bias-stability.txt. They describe current behavior;
// they are not a statement that the behavior is desirable.

const (
	analysisSeed     = 20261127
	analysisClusters = 2000
)

var analysisNodes = []string{"node-a", "node-b", "node-c", "node-d"}

func analysisRequest() scheduling.Request {
	return scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
	}
}

func analysisCandidate(node, uuid string, temp, util float64) scheduling.Candidate {
	return scheduling.Candidate{Sample: telemetry.Sample{
		NodeName:           node,
		GPUUUID:            uuid,
		TemperatureCelsius: &telemetry.Reading{Value: temp, ObservedAt: testNow},
		UtilizationPercent: &telemetry.Reading{Value: util, ObservedAt: testNow},
	}}
}

// readingFunc draws one (temperature, utilization) pair.
type readingFunc func(rng *rand.Rand) (float64, float64)

// busyReadings: integer temperature 30–80 °C, utilization 0–90 %.
func busyReadings(rng *rand.Rand) (float64, float64) {
	return float64(30 + rng.IntN(51)), float64(rng.IntN(91))
}

// idleReadings: an idle cluster, 0 % utilization at 35–40 °C.
func idleReadings(rng *rand.Rand) (float64, float64) {
	return float64(35 + rng.IntN(6)), 0
}

// randomCluster draws a cluster in which every Node has the same
// distribution, 2–8 fresh GPUs each. Any difference in win share
// between Nodes is therefore caused by the engine, not by the data.
func randomCluster(rng *rand.Rand, draw readingFunc) []scheduling.Candidate {
	cs := make([]scheduling.Candidate, 0, 8*len(analysisNodes))
	for _, node := range analysisNodes {
		for i := range 2 + rng.IntN(7) {
			temp, util := draw(rng)
			cs = append(cs, analysisCandidate(node, fmt.Sprintf("GPU-%d", i), temp, util))
		}
	}
	return cs
}

// jitter models the next scrape: utilization moves by up to ±2 points
// and temperature by up to ±1 °C, kept within the physical range.
func jitter(rng *rand.Rand, cs []scheduling.Candidate) []scheduling.Candidate {
	out := make([]scheduling.Candidate, len(cs))
	for i, c := range cs {
		s := c.Sample
		temp := s.TemperatureCelsius.Value + float64(rng.IntN(3)-1)
		util := min(max(s.UtilizationPercent.Value+float64(rng.IntN(5)-2), 0), 100)
		out[i] = analysisCandidate(s.NodeName, s.GPUUUID, temp, util)
	}
	return out
}

type analysisResult struct {
	decisions, found, topTies, flips, nodeFlips int
	wins, tieWins                               map[string]int
}

func runAnalysis(t *testing.T, draw readingFunc) analysisResult {
	t.Helper()
	engine := scheduling.NewEngine()
	req := analysisRequest()
	rng := rand.New(rand.NewPCG(analysisSeed, 1))

	res := analysisResult{wins: map[string]int{}, tieWins: map[string]int{}}
	for range analysisClusters {
		cs := randomCluster(rng, draw)
		d, err := engine.Select(cs, req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		res.decisions++
		if !d.Found {
			continue
		}
		res.found++
		res.wins[d.SelectedNode]++

		tied := 0
		for _, c := range cs {
			s := c.Sample
			if s.TemperatureCelsius.Value <= req.MaxTemperatureCelsius &&
				s.UtilizationPercent.Value <= req.MaxUtilizationPercent &&
				scheduling.Score(s.TemperatureCelsius.Value, s.UtilizationPercent.Value, 80) == d.Score {
				tied++
			}
		}
		if tied > 1 {
			res.topTies++
			res.tieWins[d.SelectedNode]++
		}

		next, err := engine.Select(jitter(rng, cs), req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if next.SelectedNode != d.SelectedNode || next.SelectedGPU != d.SelectedGPU {
			res.flips++
		}
		if next.SelectedNode != d.SelectedNode {
			res.nodeFlips++
		}
	}
	return res
}

func pct(n, total int) string {
	if total == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(total))
}

// TestBiasAndStabilityReport writes the analysis into a golden file so
// the numbers in the design doc are reproducible and reviewed.
func TestBiasAndStabilityReport(t *testing.T) {
	var b bytes.Buffer
	req := analysisRequest()
	tempPoints := scheduling.TemperatureHeadroomWeight * 100 / req.MaxTemperatureCelsius
	utilPoints := scheduling.UtilizationWeight

	fmt.Fprintf(&b, "Bias and stability analysis (seed %d, request 80 °C / 90 %% / 2m)\n\n", analysisSeed)

	fmt.Fprintf(&b, "1. Weight trade-off\n")
	fmt.Fprintf(&b, "  1 %% utilization = %.3f points, 1 °C = %.3f points, so 1 °C = %.3f %% utilization\n",
		utilPoints, tempPoints, tempPoints/utilPoints)
	hotIdle := scheduling.Score(79, 0, 80)
	coolBusy := scheduling.Score(40, 21, 80)
	fmt.Fprintf(&b, "  79 °C / 0 %% scores %.3f; 40 °C / 21 %% scores %.3f\n", hotIdle, coolBusy)
	fmt.Fprintf(&b, "  80 °C / 0 %% scores %.3f; 80.1 °C / 0 %% is rejected (cliff at the limit)\n\n",
		scheduling.Score(80, 0, 80))

	for i, sc := range []struct {
		name string
		draw readingFunc
	}{
		{"busy: integer 30-80 °C, 0-90 %", busyReadings},
		{"idle: 0 %, integer 35-40 °C", idleReadings},
	} {
		res := runAnalysis(t, sc.draw)
		fmt.Fprintf(&b, "%d. Random clusters, %s\n", i+2, sc.name)
		fmt.Fprintf(&b, "  %d clusters, 4 identical Nodes, 2-8 GPUs each; %d with a winner\n",
			res.decisions, res.found)
		fmt.Fprintf(&b, "  exact tie for the top score: %d (%s)\n", res.topTies, pct(res.topTies, res.found))
		fmt.Fprintf(&b, "  win share by Node (expected about 25%% each):\n")
		for _, n := range analysisNodes {
			fmt.Fprintf(&b, "    %s  all wins %-6s  tie wins %s\n",
				n, pct(res.wins[n], res.found), pct(res.tieWins[n], res.topTies))
		}
		fmt.Fprintf(&b, "  winner changes after one scrape of noise (util ±2, temp ±1): GPU %s, Node %s\n\n",
			pct(res.flips, res.found), pct(res.nodeFlips, res.found))
	}

	fmt.Fprintf(&b, "4. Bundled fixtures: how far the winner can drift before it loses\n")
	fmt.Fprintf(&b, "  %-22s %-8s %-14s %-14s\n", "fixture", "margin", "util points", "temperature")
	for _, f := range loadBundledFixtures(t) {
		r := runFixture(t, f)
		if !r.Found || len(r.Ranking) < 2 {
			continue
		}
		margin := r.Ranking[0].Score - r.Ranking[1].Score
		tp := scheduling.TemperatureHeadroomWeight * 100 / f.Request.MaxTemperatureCelsius
		fmt.Fprintf(&b, "  %-22s %-8.3f %-14s %-14s\n", f.Name, margin,
			fmt.Sprintf("%.2f", margin/utilPoints), fmt.Sprintf("%.2f °C", margin/tp))
	}

	checkGolden(t, filepath.Join("testdata", "reports", "bias-stability.txt"), trimTrailingSpace(b.Bytes()))
}

// TestBiasNearLimitIdleBeatsCoolBusy pins the main finding: a GPU 1 °C
// under the limit and idle outranks a GPU 39 °C cooler at 21 %.
func TestBiasNearLimitIdleBeatsCoolBusy(t *testing.T) {
	if hot, cool := scheduling.Score(79, 0, 80), scheduling.Score(40, 21, 80); hot <= cool {
		t.Fatalf("Score(79, 0) = %v, Score(40, 21) = %v: finding no longer holds, update the review", hot, cool)
	}
}

// TestBiasTieBreakFavorsFirstNode pins the tie-break finding: on an
// idle cluster of statistically identical Nodes, ties are common and
// the lexically first Node wins far more than its 25 % share.
func TestBiasTieBreakFavorsFirstNode(t *testing.T) {
	if !slices.IsSorted(analysisNodes) {
		t.Fatal("analysis Nodes must be listed in lexical order")
	}

	res := runAnalysis(t, idleReadings)
	if res.topTies*2 < res.found {
		t.Fatalf("idle clusters tied in %d of %d decisions, want most of them", res.topTies, res.found)
	}
	first, last := res.wins[analysisNodes[0]], res.wins[analysisNodes[len(analysisNodes)-1]]
	if first*2 < res.found/2 || first <= 2*last {
		t.Fatalf("idle win share = %v: finding no longer holds, update the review", res.wins)
	}
}
