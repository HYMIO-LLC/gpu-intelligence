package simulation

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// Bias and stability analysis. Week 7 Day 5 measured the v0.1
// heuristic; since Week 8 Day 1 the same clusters measure v0.2 (comfort
// band, keyed tie-break, score tolerance). The numbers quoted in the
// design docs are pinned in testdata/reports/bias-stability.txt. They
// describe behavior; the targets they are checked against come from
// the v0.2 validation plan.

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
			cs = append(cs, analysisCandidate(node, fmt.Sprintf("GPU-%s-%d", node, i), temp, util))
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

// v0.1 flip rates after one scrape (GPU level), measured in Week 7
// Day 5 on the same clusters. The v0.2 validation plan recommends the
// smallest tolerance that at least halves both.
const (
	v01BusyFlipPercent = 8.4
	v01IdleFlipPercent = 65.5
)

// analysisConfig selects the v0.2 options under test.
type analysisConfig struct {
	keyed     bool    // a distinct TieBreakKey per workload
	tolerance float64 // ScoreTolerance, requires keyed when > 0
	current   bool    // the rescan passes the first winner as CurrentPlacement
}

type analysisResult struct {
	decisions, found, topTies, flips, nodeFlips int
	wins, tieWins                               map[string]int
	scoreLoss                                   float64 // sum of best − selected score
}

// runAnalysis replays the same clusters for every configuration: the
// random stream does not depend on the decisions. Each workload keeps
// its key across the rescan, as a real retry would.
func runAnalysis(t *testing.T, draw readingFunc, cfg analysisConfig) analysisResult {
	t.Helper()
	engine := scheduling.NewEngine()
	rng := rand.New(rand.NewPCG(analysisSeed, 1))

	res := analysisResult{wins: map[string]int{}, tieWins: map[string]int{}}
	for i := range analysisClusters {
		req := analysisRequest()
		if cfg.keyed {
			req.TieBreakKey = fmt.Sprintf("workload-%d", i)
			req.ScoreTolerance = cfg.tolerance
		}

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

		// Exact ties at the best score, independent of the tolerance.
		filtered, err := scheduling.Filter(cs, analysisRequest(), testNow)
		if err != nil {
			t.Fatal(err)
		}
		ranked := scheduling.Rank(filtered.Eligible, analysisRequest())
		res.scoreLoss += ranked[0].Score - d.Score
		if len(ranked) > 1 && ranked[1].TopGroup {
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

func (r analysisResult) flipPercent() float64 {
	return 100 * float64(r.flips) / float64(r.found)
}

func pct(n, total int) string {
	if total == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(total))
}

type analysisScenario struct {
	name        string
	draw        readingFunc
	v01FlipRate float64
}

var analysisScenarios = []analysisScenario{
	{"busy: integer 30-80 °C, 0-90 %", busyReadings, v01BusyFlipPercent},
	{"idle: 0 %, integer 35-40 °C", idleReadings, v01IdleFlipPercent},
}

var analysisTolerances = []float64{0, 1, 2, 3}

// halvingTolerance returns the smallest analysed tolerance whose keyed
// GPU flip rate is at most half the v0.1 rate in sc, or -1 if none is.
func halvingTolerance(t *testing.T, sc analysisScenario) float64 {
	t.Helper()
	for _, tol := range analysisTolerances {
		res := runAnalysis(t, sc.draw, analysisConfig{keyed: true, tolerance: tol})
		if res.flipPercent() <= sc.v01FlipRate/2 {
			return tol
		}
	}
	return -1
}

func formatTolerance(tol float64) string {
	if tol < 0 {
		return fmt.Sprintf("none of %v", analysisTolerances)
	}
	return fmt.Sprintf("%g", tol)
}

// TestBiasAndStabilityReport writes the analysis into a golden file so
// the numbers in the design doc are reproducible and reviewed.
func TestBiasAndStabilityReport(t *testing.T) {
	var b bytes.Buffer
	req := analysisRequest()
	bandPoints := scheduling.TemperatureHeadroomWeight * 100 / scheduling.TemperatureComfortBandCelsius
	utilPoints := scheduling.UtilizationWeight

	fmt.Fprintf(&b, "Bias and stability analysis, scheduling v0.2 (seed %d, request 80 °C / 90 %% / 2m)\n\n", analysisSeed)

	fmt.Fprintf(&b, "1. Comfort band trade-off (band %d °C)\n", scheduling.TemperatureComfortBandCelsius)
	fmt.Fprintf(&b, "  1 %% utilization = %.3f points; inside the band 1 °C = %.3f points = %.2f %% utilization;"+
		" below the band temperature does not change the score\n",
		utilPoints, bandPoints, bandPoints/utilPoints)
	fmt.Fprintf(&b, "  79 °C / 0 %% scores %.3f; 40 °C / 21 %% scores %.3f\n",
		scheduling.Score(79, 0, req.MaxTemperatureCelsius), scheduling.Score(40, 21, req.MaxTemperatureCelsius))
	fmt.Fprintf(&b, "  80 °C / 0 %% scores %.3f; 80.1 °C / 0 %% is rejected\n\n",
		scheduling.Score(80, 0, req.MaxTemperatureCelsius))

	for i, sc := range analysisScenarios {
		fmt.Fprintf(&b, "%d. Random clusters, %s\n", i+2, sc.name)
		plain := runAnalysis(t, sc.draw, analysisConfig{})
		keyed := runAnalysis(t, sc.draw, analysisConfig{keyed: true})
		fmt.Fprintf(&b, "  %d clusters, 4 identical Nodes, 2-8 GPUs each; %d with a winner\n",
			plain.decisions, plain.found)
		fmt.Fprintf(&b, "  exact tie for the top score: %d (%s)\n", plain.topTies, pct(plain.topTies, plain.found))
		fmt.Fprintf(&b, "  win share by Node (expected about 25%% each):\n")
		fmt.Fprintf(&b, "    %-8s %-22s %s\n", "", "no key", "key per workload")
		for _, n := range analysisNodes {
			fmt.Fprintf(&b, "    %-8s all %-6s ties %-6s  all %-6s ties %s\n", n,
				pct(plain.wins[n], plain.found), pct(plain.tieWins[n], plain.topTies),
				pct(keyed.wins[n], keyed.found), pct(keyed.tieWins[n], keyed.topTies))
		}
		fmt.Fprintf(&b, "  winner changes after one scrape of noise (util ±2, temp ±1), v0.1 GPU %.1f%%:\n",
			sc.v01FlipRate)
		fmt.Fprintf(&b, "    %-24s GPU %-6s Node %-6s mean score below best\n", "no key", pct(plain.flips, plain.found),
			pct(plain.nodeFlips, plain.found))
		for _, tol := range analysisTolerances {
			res := runAnalysis(t, sc.draw, analysisConfig{keyed: true, tolerance: tol})
			fmt.Fprintf(&b, "    %-24s GPU %-6s Node %-6s %.3f\n", fmt.Sprintf("key, tolerance %g", tol),
				pct(res.flips, res.found), pct(res.nodeFlips, res.found), res.scoreLoss/float64(res.found))
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "4. Smallest tolerance that halves the v0.1 GPU flip rate\n")
	for _, sc := range analysisScenarios {
		fmt.Fprintf(&b, "  %-32s %s\n", strings.SplitN(sc.name, ":", 2)[0]+fmt.Sprintf(" (target %.2f%%)", sc.v01FlipRate/2),
			formatTolerance(halvingTolerance(t, sc)))
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "5. Bundled fixtures: how far the winner can drift before it loses\n")
	fmt.Fprintf(&b, "  %-22s %-8s %-14s %-14s\n", "fixture", "margin", "util points", "°C in band")
	for _, f := range loadBundledFixtures(t) {
		r := runFixture(t, f)
		if !r.Found || len(r.Ranking) < 2 {
			continue
		}
		margin := r.Ranking[0].Score - r.Ranking[1].Score
		fmt.Fprintf(&b, "  %-22s %-8.3f %-14s %-14s\n", f.Name, margin,
			fmt.Sprintf("%.2f", margin/utilPoints), fmt.Sprintf("%.2f °C", margin/bandPoints))
	}

	checkGolden(t, filepath.Join("testdata", "reports", "bias-stability.txt"), trimTrailingSpace(b.Bytes()))
}

// TestBiasCoolBusyBeatsNearLimitIdle pins the comfort band fix: a GPU
// 39 °C cooler at 21 % outranks an idle GPU 1 °C under the limit.
// Under v0.1 the order was reversed (70.375 vs 70.300).
func TestBiasCoolBusyBeatsNearLimitIdle(t *testing.T) {
	if hot, cool := scheduling.Score(79, 0, 80), scheduling.Score(40, 21, 80); hot >= cool {
		t.Fatalf("Score(79, 0) = %v, Score(40, 21) = %v, want the cool GPU ahead", hot, cool)
	}
}

// TestBiasTieBreakFavorsFirstNode pins the remaining bias without a
// key: on an idle cluster of statistically identical Nodes, ties are
// common and the lexically first Node wins far more than its share.
func TestBiasTieBreakFavorsFirstNode(t *testing.T) {
	if !slices.IsSorted(analysisNodes) {
		t.Fatal("analysis Nodes must be listed in lexical order")
	}

	res := runAnalysis(t, idleReadings, analysisConfig{})
	if res.topTies*2 < res.found {
		t.Fatalf("idle clusters tied in %d of %d decisions, want most of them", res.topTies, res.found)
	}
	first, last := res.wins[analysisNodes[0]], res.wins[analysisNodes[len(analysisNodes)-1]]
	if first*2 < res.found/2 || first <= 2*last {
		t.Fatalf("idle win share = %v: finding no longer holds, update the review", res.wins)
	}
}

// TestBiasKeySpreadsIdleWins checks the validation-plan target: with a
// distinct key per workload each of the 4 Nodes wins 25 % ± 5 %.
func TestBiasKeySpreadsIdleWins(t *testing.T) {
	res := runAnalysis(t, idleReadings, analysisConfig{keyed: true})
	for _, n := range analysisNodes {
		share := 100 * float64(res.wins[n]) / float64(res.found)
		if share < 20 || share > 30 {
			t.Fatalf("keyed idle win share = %v, want each Node within 25 %% ± 5 %%", res.wins)
		}
	}
}

// TestBiasToleranceStabilizesIdle checks the validation-plan target on
// idle clusters: some analysed tolerance at least halves the v0.1 flip
// rate. In both scenarios a larger tolerance never flips more often.
func TestBiasToleranceStabilizesIdle(t *testing.T) {
	if tol := halvingTolerance(t, analysisScenarios[1]); tol < 0 {
		t.Fatalf("no tolerance in %v halves the v0.1 idle flip rate", analysisTolerances)
	}
	for _, sc := range analysisScenarios {
		prev := 101.0
		for _, tol := range analysisTolerances {
			res := runAnalysis(t, sc.draw, analysisConfig{keyed: true, tolerance: tol})
			if res.flipPercent() > prev {
				t.Fatalf("%s: tolerance %g flips %.1f%%, more than the smaller tolerance (%.1f%%)",
					sc.name, tol, res.flipPercent(), prev)
			}
			prev = res.flipPercent()
		}
	}
}

// TestBiasBandRaisesBusyFlips pins the open v0.2 finding: on busy
// clusters the comfort band makes 1 °C worth 1.5 points instead of
// 0.375, so one scrape of noise changes the winner more often than in
// v0.1, and no analysed tolerance halves the v0.1 rate.
func TestBiasBandRaisesBusyFlips(t *testing.T) {
	busy := analysisScenarios[0]
	res := runAnalysis(t, busy.draw, analysisConfig{keyed: true})
	if res.flipPercent() <= busy.v01FlipRate || halvingTolerance(t, busy) >= 0 {
		t.Fatalf("busy flip rate %.1f%% (v0.1 %.1f%%): finding no longer holds, update the review",
			res.flipPercent(), busy.v01FlipRate)
	}
}

// Smoothing analysis (Week 9 Day 5). A decision on averaged readings
// uses the mean of the last `window` scrapes; the next decision, one
// scrape later, shares window-1 of them. Two noise models bound the
// effect: drift (every scrape moves from the previous one, the model
// of the flip-rate rows above) and noise (every scrape scatters around
// a fixed value).

var smoothingWindows = []int{1, 2, 4, 6}

const smoothingScrapeInterval = 15 * time.Second

type scrapeModel struct {
	name string
	next func(rng *rand.Rand, base, prev []scheduling.Candidate) []scheduling.Candidate
}

var scrapeModels = []scrapeModel{
	{"drift", func(rng *rand.Rand, _, prev []scheduling.Candidate) []scheduling.Candidate { return jitter(rng, prev) }},
	{"noise", func(rng *rand.Rand, base, _ []scheduling.Candidate) []scheduling.Candidate { return jitter(rng, base) }},
}

// averageScrapes returns one candidate per GPU with the mean
// temperature and utilization of the given scrapes.
func averageScrapes(scrapes [][]scheduling.Candidate) []scheduling.Candidate {
	out := make([]scheduling.Candidate, len(scrapes[0]))
	for i, c := range scrapes[0] {
		var temp, util float64
		for _, s := range scrapes {
			temp += s[i].Sample.TemperatureCelsius.Value
			util += s[i].Sample.UtilizationPercent.Value
		}
		n := float64(len(scrapes))
		out[i] = analysisCandidate(c.Sample.NodeName, c.Sample.GPUUUID, temp/n, util/n)
	}
	return out
}

// runSmoothing returns the GPU flip rate, in percent, between two
// decisions one scrape apart, each on readings averaged over window
// scrapes. Window 1 is the unsmoothed engine. With cfg.current the
// second decision is told the first winner is the current placement.
func runSmoothing(t *testing.T, draw readingFunc, model scrapeModel, window int, cfg analysisConfig) float64 {
	t.Helper()
	engine := scheduling.NewEngine()
	rng := rand.New(rand.NewPCG(analysisSeed, 2))

	found, flips := 0, 0
	for i := range analysisClusters {
		req := analysisRequest()
		if cfg.keyed {
			req.TieBreakKey = fmt.Sprintf("workload-%d", i)
			req.ScoreTolerance = cfg.tolerance
		}

		base := randomCluster(rng, draw)
		scrapes := [][]scheduling.Candidate{base}
		for len(scrapes) <= window {
			scrapes = append(scrapes, model.next(rng, base, scrapes[len(scrapes)-1]))
		}
		d, err := engine.Select(averageScrapes(scrapes[:window]), req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Found {
			continue
		}
		found++
		if cfg.current {
			req.CurrentPlacement = scheduling.Placement{NodeName: d.SelectedNode, GPUUUID: d.SelectedGPU}
		}
		next, err := engine.Select(averageScrapes(scrapes[1:]), req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if next.SelectedNode != d.SelectedNode || next.SelectedGPU != d.SelectedGPU {
			flips++
		}
	}
	return 100 * float64(flips) / float64(found)
}

// smoothingLagScrapes returns how many scrapes after an idle GPU at
// 40 °C goes to 100 % utilization it is still eligible when readings
// are averaged over window scrapes.
func smoothingLagScrapes(t *testing.T, window int) int {
	t.Helper()
	engine := scheduling.NewEngine()
	scrapes := make([][]scheduling.Candidate, 0, 2*window)
	for range window {
		scrapes = append(scrapes, []scheduling.Candidate{analysisCandidate("node-a", "GPU-node-a-0", 40, 0)})
	}
	for lag := 0; ; lag++ {
		scrapes = append(scrapes, []scheduling.Candidate{analysisCandidate("node-a", "GPU-node-a-0", 40, 100)})
		d, err := engine.Select(averageScrapes(scrapes[len(scrapes)-window:]), analysisRequest(), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Found {
			return lag
		}
	}
}

// TestSmoothingReport writes the smoothing analysis into a golden file.
func TestSmoothingReport(t *testing.T) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Smoothing analysis, scheduling v0.2 (seed %d, request 80 °C / 90 %% / 2m, scrape every %s)\n\n",
		analysisSeed, smoothingScrapeInterval)
	b.WriteString("Readings averaged over the last N scrapes; GPU winner changes between two decisions one scrape apart.\n")
	b.WriteString("drift: each scrape moves from the previous one (util ±2, temp ±1)\n")
	b.WriteString("noise: each scrape scatters around a fixed value (util ±2, temp ±1)\n")
	b.WriteString("+ placement: the second decision passes the first winner as the current placement (Week 10 Day 4)\n\n")

	configs := []struct {
		name string
		cfg  analysisConfig
	}{
		{"no key", analysisConfig{}},
		{"key, tolerance 0", analysisConfig{keyed: true}},
		{"key, tolerance 2", analysisConfig{keyed: true, tolerance: 2}},
		{"tol 0 + placement", analysisConfig{keyed: true, current: true}},
		{"tol 2 + placement", analysisConfig{keyed: true, tolerance: 2, current: true}},
	}
	for i, sc := range analysisScenarios {
		fmt.Fprintf(&b, "%d. Random clusters, %s\n", i+1, sc.name)
		fmt.Fprintf(&b, "    %-18s %-6s", "", "model")
		for _, w := range smoothingWindows {
			fmt.Fprintf(&b, " %-9s", fmt.Sprintf("N=%d", w))
		}
		b.WriteString("\n")
		for _, c := range configs {
			for _, m := range scrapeModels {
				fmt.Fprintf(&b, "    %-18s %-6s", c.name, m.name)
				for _, w := range smoothingWindows {
					fmt.Fprintf(&b, " %-9s", fmt.Sprintf("%.1f%%", runSmoothing(t, sc.draw, m, w, c.cfg)))
				}
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "%d. Lag: an idle GPU at 40 °C goes to 100 %% utilization\n", len(analysisScenarios)+1)
	for _, w := range smoothingWindows {
		lag := smoothingLagScrapes(t, w)
		fmt.Fprintf(&b, "    N=%d (window %s): still eligible for %d scrape(s) after the change (%s)\n",
			w, time.Duration(w)*smoothingScrapeInterval, lag, time.Duration(lag)*smoothingScrapeInterval)
	}

	checkGolden(t, filepath.Join("testdata", "reports", "smoothing.txt"), trimTrailingSpace(b.Bytes()))
}

// TestCurrentPlacementNeverFlipsMore checks the Week 10 Day 4 rule on
// both scenarios and models: passing the current placement never makes
// a rescan change the winner more often, for every window. In a
// decision the placement can only move the previous winner first.
func TestCurrentPlacementNeverFlipsMore(t *testing.T) {
	for _, sc := range analysisScenarios {
		for _, m := range scrapeModels {
			for _, tol := range []float64{0, 2} {
				for _, w := range smoothingWindows {
					base := runSmoothing(t, sc.draw, m, w, analysisConfig{keyed: true, tolerance: tol})
					sticky := runSmoothing(t, sc.draw, m, w, analysisConfig{keyed: true, tolerance: tol, current: true})
					if sticky > base {
						t.Fatalf("%s %s tolerance %g N=%d: %.1f%% with placement, %.1f%% without",
							sc.name, m.name, tol, w, sticky, base)
					}
				}
			}
		}
	}
}

// TestSmoothingReducesBusyFlips checks the Day 5 decision basis on
// busy clusters: a longer window never flips more, and a 4-scrape
// window (1 minute at a 15 s scrape) brings v0.2 below the v0.1 flip
// rate under both noise models. It halves the unsmoothed rate only
// under the noise model; drift needs about 6 scrapes.
func TestSmoothingReducesBusyFlips(t *testing.T) {
	busy := analysisScenarios[0]
	cfg := analysisConfig{keyed: true}
	for _, m := range scrapeModels {
		prev := 101.0
		for _, w := range smoothingWindows {
			rate := runSmoothing(t, busy.draw, m, w, cfg)
			if rate > prev {
				t.Fatalf("%s: window %d flips %.1f%%, more than the shorter window (%.1f%%)", m.name, w, rate, prev)
			}
			prev = rate
		}
		if rate := runSmoothing(t, busy.draw, m, 4, cfg); rate >= busy.v01FlipRate {
			t.Fatalf("%s: window 4 flips %.1f%%, want below the v0.1 rate %.1f%%", m.name, rate, busy.v01FlipRate)
		}
	}
}

// trimTrailingSpace removes the padding tabwriter leaves after an
// empty last column.
func trimTrailingSpace(data []byte) []byte {
	lines := bytes.Split(data, []byte("\n"))
	for i, line := range lines {
		lines[i] = bytes.TrimRight(line, " ")
	}
	return bytes.Join(lines, []byte("\n"))
}
