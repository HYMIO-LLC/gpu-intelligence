package scheduling

import (
	"math"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

func withClaim(c Candidate, claimedMiB float64) Candidate {
	c.ClaimedMiB = claimedMiB
	return c
}

func TestFilterClaims(t *testing.T) {
	const request = 16000
	req := validRequest()
	req.MemoryRequestMiB = request
	free := withMemory(gpu(nodeA, gpu1, 60, 50), 24000, testNow)

	tests := []struct {
		name       string
		candidate  Candidate
		wantReason string // empty means eligible
	}{
		{name: "no claim", candidate: free},
		{name: "available equal to request", candidate: withClaim(free, 8000)},
		{name: "available one MiB below request", candidate: withClaim(free, 8001), wantReason: ReasonInsufficientMemory},
		{name: "claimed above free", candidate: withClaim(free, 30000), wantReason: ReasonInsufficientMemory},
		{name: "claimed NaN", candidate: withClaim(free, math.NaN()), wantReason: ReasonInvalidClaim},
		{name: "claimed +Inf", candidate: withClaim(free, math.Inf(1)), wantReason: ReasonInvalidClaim},
		{name: "claimed -Inf", candidate: withClaim(free, math.Inf(-1)), wantReason: ReasonInvalidClaim},
		{name: "claimed negative", candidate: withClaim(free, -1), wantReason: ReasonInvalidClaim},
		{
			// A negative claim must never add capacity: without the
			// InvalidClaim check it would admit this GPU.
			name:       "negative claim on a GPU too small",
			candidate:  withClaim(withMemory(gpu(nodeA, gpu1, 60, 50), 8000, testNow), -8000),
			wantReason: ReasonInvalidClaim,
		},
		{
			name:       "free unknown keeps UnknownMemoryCapacity",
			candidate:  withClaim(gpu(nodeA, gpu1, 60, 50), math.NaN()),
			wantReason: ReasonUnknownMemoryCapacity,
		},
		{
			name:       "stale free keeps StaleTelemetry",
			candidate:  withClaim(withMemory(gpu(nodeA, gpu1, 60, 50), 24000, testNow.Add(-time.Hour)), -1),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name:       "limits are checked before claims",
			candidate:  withClaim(withMemory(gpu(nodeA, gpu1, 95, 50), 24000, testNow), math.NaN()),
			wantReason: ReasonTemperatureExceeded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := Filter([]Candidate{tt.candidate}, req, testNow)
			if err != nil {
				t.Fatalf("Filter() unexpected error: %v", err)
			}
			if tt.wantReason == "" {
				if len(result.Eligible) != 1 {
					t.Fatalf("Filter() = %+v, want eligible", result)
				}
				return
			}
			if len(result.Rejections) != 1 || result.Rejections[0].Reason != tt.wantReason {
				t.Fatalf("Filter() = %+v, want reason %s", result, tt.wantReason)
			}
		})
	}
}

func TestFilterClaimsIgnoredWithoutMemoryRequest(t *testing.T) {
	candidates := []Candidate{
		withClaim(withMemory(gpu(nodeA, gpu1, 60, 50), 1000, testNow), 50000),
		withClaim(gpu(nodeB, gpuB1, 60, 50), math.NaN()),
		withClaim(gpu(nodeB, "GPU-b2", 60, 50), -1),
	}
	result, err := Filter(candidates, validRequest(), testNow)
	if err != nil {
		t.Fatalf("Filter() unexpected error: %v", err)
	}
	if len(result.Eligible) != len(candidates) {
		t.Fatalf("Filter() = %+v, want all eligible", result)
	}
}

func TestSelectClaimsDoNotChangeScore(t *testing.T) {
	req := validRequest()
	req.MemoryRequestMiB = 1000
	c := withMemory(gpu(nodeA, gpu1, 60, 50), 24000, testNow)

	plain, err := NewEngine().Select([]Candidate{c}, req, testNow)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := NewEngine().Select([]Candidate{withClaim(c, 20000)}, req, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if !plain.Found || !claimed.Found || plain.Score != claimed.Score {
		t.Fatalf("score without claim %v, with claim %v", plain, claimed)
	}
}

// TestSelectClaimsPreventDoubleAllocation replays the Week 8 example:
// one GPU with 24000 MiB free and two decisions for 16000 MiB before
// the next scrape. Without claims the second decision oversubscribes
// the GPU; with the first decision's claim it is rejected.
func TestSelectClaimsPreventDoubleAllocation(t *testing.T) {
	req := validRequest()
	req.MemoryRequestMiB = 16000
	snapshot := []Candidate{{Sample: telemetry.Sample{
		NodeName:           nodeA,
		GPUUUID:            gpu1,
		TemperatureCelsius: &telemetry.Reading{Value: 50, ObservedAt: testNow},
		UtilizationPercent: &telemetry.Reading{Value: 10, ObservedAt: testNow},
		MemoryFreeMiB:      &telemetry.Reading{Value: 24000, ObservedAt: testNow},
	}}}
	engine := NewEngine()

	first, err := engine.Select(snapshot, req, testNow)
	if err != nil || !first.Found {
		t.Fatalf("decision A = %+v, %v; want selected", first, err)
	}

	unclaimed, err := engine.Select(snapshot, req, testNow.Add(4*time.Second))
	if err != nil || !unclaimed.Found {
		t.Fatalf("decision B without claims = %+v, %v; want selected (oversubscribed)", unclaimed, err)
	}

	claimed := []Candidate{withClaim(snapshot[0], req.MemoryRequestMiB)}
	second, err := engine.Select(claimed, req, testNow.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if second.Found || len(second.Rejections) != 1 || second.Rejections[0].Reason != ReasonInsufficientMemory {
		t.Fatalf("decision B with claims = %+v, want InsufficientMemory", second)
	}
}
