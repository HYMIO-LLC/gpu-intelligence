package scheduling

import "math"

// Scoring weights. They sum to 1, so scores stay in [0, 100].
//
// This is an initial, explainable heuristic. It has not been validated
// against real GPU workloads and does not represent available compute
// or memory capacity.
const (
	UtilizationWeight         = 0.7
	TemperatureHeadroomWeight = 0.3
)

// TemperatureComfortBandCelsius is the width of the band below the
// temperature limit in which temperature credit falls from full to
// zero. A GPU at least this far below the limit gets full credit, so
// cool GPUs are compared on utilization alone. The value is a starting
// point, not tuned on real workloads; per-GPU-model bands are out of
// scope.
const TemperatureComfortBandCelsius = 20

// scoreScale sets score precision to 1e-6 points. Rounding to a fixed
// grid removes floating-point noise, so mathematically equal scores
// are bit-identical and fall through to the tie-break. Each score is
// rounded on its own, so the ordering stays transitive, unlike an
// epsilon comparison.
const scoreScale = 1e6

// Score rates one GPU for a single-GPU workload. Higher is better.
//
//	score    = 0.7 × (100 − utilizationPercent)
//	         + 0.3 × headroom
//	headroom = clamp(100 × (maxTemp − temp) / band, 0, 100)
//	band     = min(TemperatureComfortBandCelsius, maxTemp)
//
// Inputs are expected to come from a candidate that passed Filter.
// Both terms are clamped to [0, 100], so the result is always finite
// and within [0, 100]. The result is rounded to 1e-6 so that equal
// scores compare equal. Non-finite inputs or a non-positive
// maxTemperatureCelsius score 0, the lowest possible value.
func Score(
	temperatureCelsius float64,
	utilizationPercent float64,
	maxTemperatureCelsius float64,
) float64 {
	if !isFinite(temperatureCelsius) ||
		!isFinite(utilizationPercent) ||
		!isFinite(maxTemperatureCelsius) ||
		maxTemperatureCelsius <= 0 {
		return 0
	}

	idle := clamp(100-utilizationPercent, 0, 100)
	band := math.Min(TemperatureComfortBandCelsius, maxTemperatureCelsius)
	headroom := clamp(
		100*(maxTemperatureCelsius-temperatureCelsius)/band,
		0,
		100,
	)

	score := UtilizationWeight*idle + TemperatureHeadroomWeight*headroom
	return roundScore(score)
}

// scoreCandidate scores a candidate that has passed Filter.
func scoreCandidate(c Candidate, request Request) float64 {
	return Score(
		c.Sample.TemperatureCelsius.Value,
		c.Sample.UtilizationPercent.Value,
		request.MaxTemperatureCelsius,
	)
}

// roundScore puts v on the same 1e-6 grid as Score.
func roundScore(v float64) float64 {
	return math.Round(v*scoreScale) / scoreScale
}

func clamp(v, lo, hi float64) float64 {
	return math.Min(math.Max(v, lo), hi)
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
