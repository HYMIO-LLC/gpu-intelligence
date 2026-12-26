package claims

import (
	"math"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

var testNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

const (
	nodeA = "node-a"
	nodeB = "node-b"
	gpu0  = "GPU-0"
	gpu1  = "GPU-1"
)

func candidate(node, gpu string) scheduling.Candidate {
	return scheduling.Candidate{Sample: telemetry.Sample{NodeName: node, GPUUUID: gpu}}
}

func claim(node, gpu string, memoryMiB int64, expiresIn time.Duration) Claim {
	return Claim{NodeName: node, GPUUUID: gpu, MemoryMiB: memoryMiB, ExpiresAt: testNow.Add(expiresIn)}
}

func TestClaimActive(t *testing.T) {
	c := claim(nodeA, gpu0, 1, 10*time.Minute)
	tests := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"long before expiry", testNow, true},
		{"one nanosecond before expiry", c.ExpiresAt.Add(-time.Nanosecond), true},
		{"at expiry", c.ExpiresAt, false},
		{"after expiry", c.ExpiresAt.Add(time.Second), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.Active(tt.now); got != tt.want {
				t.Fatalf("Active(%v) = %v, want %v", tt.now, got, tt.want)
			}
		})
	}
}

func TestApply(t *testing.T) {
	candidates := []scheduling.Candidate{
		candidate(nodeA, gpu0),
		candidate(nodeA, gpu1),
		candidate(nodeB, gpu0), // same UUID on another Node: its own key
	}
	tests := []struct {
		name   string
		claims []Claim
		want   []float64
	}{
		{name: "no claims", want: []float64{0, 0, 0}},
		{
			name:   "sums active claims per GPU",
			claims: []Claim{claim(nodeA, gpu0, 8000, time.Minute), claim(nodeA, gpu0, 4000, time.Hour)},
			want:   []float64{12000, 0, 0},
		},
		{
			name:   "expired claim ignored",
			claims: []Claim{claim(nodeA, gpu1, 8000, 0), claim(nodeA, gpu1, 2000, -time.Minute)},
			want:   []float64{0, 0, 0},
		},
		{
			name:   "Node and GPU both match",
			claims: []Claim{claim(nodeB, gpu0, 1000, time.Minute)},
			want:   []float64{0, 0, 1000},
		},
		{
			name:   "claim for an unknown GPU has no effect",
			claims: []Claim{claim("node-x", "GPU-x", 1000, time.Minute)},
			want:   []float64{0, 0, 0},
		},
		{
			name:   "zero memory is invalid for its GPU only",
			claims: []Claim{claim(nodeA, gpu0, 0, time.Minute), claim(nodeA, gpu1, 500, time.Minute)},
			want:   []float64{math.NaN(), 500, 0},
		},
		{
			name:   "negative memory is invalid",
			claims: []Claim{claim(nodeA, gpu1, -1, time.Minute)},
			want:   []float64{0, math.NaN(), 0},
		},
		{
			name:   "zero expiry is invalid, not expired",
			claims: []Claim{{NodeName: nodeB, GPUUUID: gpu0, MemoryMiB: 1000}},
			want:   []float64{0, 0, math.NaN()},
		},
		{
			name:   "expired invalid claim is still invalid",
			claims: []Claim{claim(nodeA, gpu0, -5, -time.Hour), claim(nodeA, gpu0, 100, time.Hour)},
			want:   []float64{math.NaN(), 0, 0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Apply(candidates, tt.claims, testNow)
			for i, c := range got {
				w := tt.want[i]
				if c.ClaimedMiB != w && !(math.IsNaN(w) && math.IsNaN(c.ClaimedMiB)) {
					t.Fatalf("candidate %d ClaimedMiB = %v, want %v", i, c.ClaimedMiB, w)
				}
			}
			for _, c := range candidates {
				if c.ClaimedMiB != 0 {
					t.Fatal("Apply modified its input")
				}
			}
		})
	}
}

func TestApplyReplacesClaimedMiB(t *testing.T) {
	c := candidate(nodeA, gpu0)
	c.ClaimedMiB = 9999
	got := Apply([]scheduling.Candidate{c}, nil, testNow)
	if got[0].ClaimedMiB != 0 {
		t.Fatalf("ClaimedMiB = %v, want 0", got[0].ClaimedMiB)
	}
}
