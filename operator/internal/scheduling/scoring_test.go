package scheduling

import (
	"math"
	"testing"
)

func TestScore(t *testing.T) {
	tests := []struct {
		name    string
		temp    float64
		util    float64
		maxTemp float64
		want    float64
	}{
		// 0.7 × idle + 0.3 × headroom, maxTemp = 80 unless noted.
		// The comfort band is the last 20 °C below the limit.
		{name: "idle and cold", temp: 0, util: 0, maxTemp: 80, want: 100},
		{name: "typical", temp: 60, util: 50, maxTemp: 80, want: 0.7*50 + 0.3*100},
		{name: "lightly loaded and cool", temp: 40, util: 20, maxTemp: 80, want: 0.7*80 + 0.3*100},
		{name: "at the band edge", temp: 60, util: 0, maxTemp: 80, want: 100},
		{name: "inside the band", temp: 70, util: 0, maxTemp: 80, want: 0.7*100 + 0.3*50},
		{name: "one degree below limit", temp: 79, util: 0, maxTemp: 80, want: 0.7*100 + 0.3*5},
		{name: "band narrower than limit", temp: 5, util: 0, maxTemp: 10, want: 0.7*100 + 0.3*50},
		{name: "band at the minimum limit", temp: 0.5, util: 0, maxTemp: 1, want: 0.7*100 + 0.3*50},
		{name: "at temperature limit", temp: 80, util: 50, maxTemp: 80, want: 0.7 * 50},
		{name: "fully loaded at limit", temp: 80, util: 100, maxTemp: 80, want: 0},
		{name: "below zero celsius clamps headroom", temp: -10, util: 0, maxTemp: 80, want: 100},
		{name: "above limit clamps headroom", temp: 90, util: 0, maxTemp: 80, want: 70},
		{name: "utilization above 100 clamps idle", temp: 0, util: 150, maxTemp: 80, want: 30},
		{name: "negative utilization clamps idle", temp: 80, util: -5, maxTemp: 80, want: 70},
		{name: "NaN temperature", temp: math.NaN(), util: 0, maxTemp: 80, want: 0},
		{name: "Inf utilization", temp: 0, util: math.Inf(-1), maxTemp: 80, want: 0},
		{name: "zero max temperature", temp: 0, util: 0, maxTemp: 0, want: 0},
		{name: "negative max temperature", temp: 0, util: 0, maxTemp: -1, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Score(tt.temp, tt.util, tt.maxTemp)
			if math.Abs(got-tt.want) > 1e-9 {
				t.Fatalf("Score(%v, %v, %v) = %v, want %v",
					tt.temp, tt.util, tt.maxTemp, got, tt.want)
			}
			if got < 0 || got > 100 || !isFinite(got) {
				t.Fatalf("Score() = %v, want finite value in [0, 100]", got)
			}
		})
	}
}

// TestScoreMonotonic checks that a busier GPU always scores lower, a
// hotter GPU never scores higher, and inside the comfort band a hotter
// GPU always scores lower.
func TestScoreMonotonic(t *testing.T) {
	const maxTemp = 80
	const bandStart = maxTemp - TemperatureComfortBandCelsius

	for temp := 0.0; temp <= maxTemp; temp += 5 {
		for util := 0.0; util < 100; util += 5 {
			base := Score(temp, util, maxTemp)
			if busier := Score(temp, util+5, maxTemp); busier >= base {
				t.Fatalf("Score(%v, %v) = %v not below Score(%v, %v) = %v",
					temp, util+5, busier, temp, util, base)
			}
			if temp+5 > maxTemp {
				continue
			}
			hotter := Score(temp+5, util, maxTemp)
			if hotter > base {
				t.Fatalf("Score(%v, %v) = %v above Score(%v, %v) = %v",
					temp+5, util, hotter, temp, util, base)
			}
			if temp >= bandStart && hotter >= base {
				t.Fatalf("inside the band: Score(%v, %v) = %v not below Score(%v, %v) = %v",
					temp+5, util, hotter, temp, util, base)
			}
		}
	}
}

// TestScoreComfortBandOrdersCoolBusyFirst pins the reason for the
// band: a cool GPU at 21 % beats an idle GPU 1 °C below the limit.
func TestScoreComfortBandOrdersCoolBusyFirst(t *testing.T) {
	if hot, cool := Score(79, 0, 80), Score(40, 21, 80); hot >= cool {
		t.Fatalf("Score(79, 0) = %v, Score(40, 21) = %v, want the cool GPU ahead", hot, cool)
	}
}

// TestScoreEqualInputsCompareEqual checks that mathematically equal
// scores are bit-identical, so they reach the NodeName/GPUUUID
// tie-break instead of being ordered by floating-point rounding.
//
// With integer inputs and maxTemp = 80 every exact score is a multiple
// of 1/10, so equal multiples must produce equal float64 values.
func TestScoreEqualInputsCompareEqual(t *testing.T) {
	const maxTemp = 80

	byExact := map[int]float64{}
	for temp := 0; temp <= maxTemp; temp++ {
		for util := 0; util <= 100; util++ {
			// 10 × score = 7 × (100 − util) + 15 × min(80 − temp, 20),
			// exactly.
			exact := 7*(100-util) + 15*min(maxTemp-temp, TemperatureComfortBandCelsius)
			got := Score(float64(temp), float64(util), maxTemp)

			if prev, ok := byExact[exact]; ok && prev != got {
				t.Fatalf("Score(%d, %d) = %.17g, want %.17g (same exact score %d/10)",
					temp, util, got, prev, exact)
			}
			byExact[exact] = got
		}
	}
}
