package scheduling

import (
	"fmt"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// benchCandidates returns n distinct GPUs, 8 per Node, with spread
// temperatures, utilizations and free memory, all observed at testNow.
func benchCandidates(n int) []Candidate {
	out := make([]Candidate, 0, n)
	for i := range n {
		at := func(v float64) *telemetry.Reading {
			return &telemetry.Reading{Value: v, ObservedAt: testNow}
		}
		out = append(out, Candidate{Sample: telemetry.Sample{
			NodeName:               fmt.Sprintf("node-%03d", i/8),
			GPUUUID:                fmt.Sprintf("GPU-%04d", i),
			TemperatureCelsius:     at(float64(35 + i%50)),
			PeakTemperatureCelsius: at(float64(38 + i%50)),
			UtilizationPercent:     at(float64(i * 7 % 100)),
			MemoryFreeMiB:          at(float64(1024 * (i%24 + 1))),
		}})
	}
	return out
}

// BenchmarkSelect measures one engine decision. The request checks
// memory and uses a tie-break key with a tolerance, the most
// expensive path.
func BenchmarkSelect(b *testing.B) {
	req := Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
		TieBreakKey:           testKey,
		ScoreTolerance:        2,
		MemoryRequestMiB:      8192,
	}
	for _, n := range []int{8, 64, 512} {
		b.Run(fmt.Sprintf("candidates=%d", n), func(b *testing.B) {
			candidates := benchCandidates(n)
			engine := NewEngine()
			b.ReportAllocs()
			for b.Loop() {
				if _, err := engine.Select(candidates, req, testNow); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
