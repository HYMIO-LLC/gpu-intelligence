package explain

import (
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

var testNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

const (
	testNodeA = "node-a"
	testGPU0  = "GPU-0"
)

func TestRejectionDetail(t *testing.T) {
	req := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
	}
	reading := func(v float64, age time.Duration) *telemetry.Reading {
		return &telemetry.Reading{Value: v, ObservedAt: testNow.Add(-age)}
	}
	sample := func(temp, util *telemetry.Reading) telemetry.Sample {
		return telemetry.Sample{
			NodeName: testNodeA, GPUUUID: testGPU0,
			TemperatureCelsius: temp, UtilizationPercent: util,
		}
	}
	fresh := reading(50, 0)

	tests := []struct {
		name   string
		sample telemetry.Sample
		reason string
		copies int
		want   string
	}{
		{
			name:   "empty Node name",
			sample: telemetry.Sample{GPUUUID: "GPU-0"},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "empty Node name",
		},
		{
			name:   "empty Node name and UUID",
			sample: telemetry.Sample{},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "empty Node name and GPU UUID",
		},
		{
			name:   "whitespace-only Node name, padded UUID",
			sample: telemetry.Sample{NodeName: " ", GPUUUID: "GPU-0 "},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "empty Node name; leading or trailing whitespace in GPU UUID",
		},
		{
			name:   "padded Node name and UUID",
			sample: telemetry.Sample{NodeName: "\tnode-a", GPUUUID: " GPU-0"},
			reason: scheduling.ReasonInvalidIdentity,
			want:   "leading or trailing whitespace in Node name and GPU UUID",
		},
		{
			name:   "duplicate",
			sample: sample(fresh, fresh),
			reason: scheduling.ReasonDuplicateGPU,
			copies: 3,
			want:   "3 samples reported for the same Node and GPU UUID",
		},
		{
			name:   "both readings missing",
			sample: sample(nil, nil),
			reason: scheduling.ReasonMissingTelemetry,
			want:   "no temperature or utilization reading",
		},
		{
			name:   "utilization missing",
			sample: sample(fresh, nil),
			reason: scheduling.ReasonMissingTelemetry,
			want:   "no utilization reading",
		},
		{
			name:   "invalid value",
			sample: sample(fresh, reading(150, 0)),
			reason: scheduling.ReasonInvalidTelemetry,
			want:   "invalid utilization value",
		},
		{
			name:   "future temperature",
			sample: sample(reading(50, -30*time.Second), fresh),
			reason: scheduling.ReasonFutureTelemetry,
			want:   "temperature observed 30s in the future",
		},
		{
			name:   "stale utilization",
			sample: sample(fresh, reading(10, 3*time.Minute)),
			reason: scheduling.ReasonStaleTelemetry,
			want:   "utilization is 3m0s old, limit 2m0s",
		},
		{
			name:   "future checked per reading in Filter order",
			sample: sample(reading(50, 5*time.Minute), reading(10, -time.Second)),
			reason: scheduling.ReasonStaleTelemetry,
			want:   "temperature is 5m0s old, limit 2m0s",
		},
		{
			name:   "temperature exceeded",
			sample: sample(reading(80.5, 0), fresh),
			reason: scheduling.ReasonTemperatureExceeded,
			want:   "temperature 80.5 °C exceeds limit 80 °C",
		},
		{
			name:   "utilization exceeded",
			sample: sample(fresh, reading(97, 0)),
			reason: scheduling.ReasonUtilizationExceeded,
			want:   "utilization 97 % exceeds limit 90 %",
		},
		{
			name:   "unknown reason",
			sample: sample(fresh, fresh),
			reason: "SomethingElse",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rejectionDetail(scheduling.Candidate{Sample: tt.sample}, tt.reason, tt.copies, req, testNow)
			if got != tt.want {
				t.Fatalf("rejectionDetail() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRejectionDetailMemory(t *testing.T) {
	req := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
		MemoryRequestMiB:      8192,
	}
	reading := func(v float64, age time.Duration) *telemetry.Reading {
		return &telemetry.Reading{Value: v, ObservedAt: testNow.Add(-age)}
	}
	sample := func(used, free, reserved *telemetry.Reading) telemetry.Sample {
		return telemetry.Sample{
			NodeName: testNodeA, GPUUUID: testGPU0,
			TemperatureCelsius: reading(50, 0), UtilizationPercent: reading(10, 0),
			MemoryUsedMiB: used, MemoryFreeMiB: free, MemoryReservedMiB: reserved,
		}
	}

	tests := []struct {
		name   string
		sample telemetry.Sample
		reason string
		want   string
	}{
		{
			name:   "unknown capacity",
			sample: sample(reading(1024, 0), nil, nil),
			reason: scheduling.ReasonUnknownMemoryCapacity,
			want:   "no free memory reading, 8192 MiB requested",
		},
		{
			name:   "insufficient with total",
			sample: sample(reading(15873, 0), reading(8191, 0), reading(512, 0)),
			reason: scheduling.ReasonInsufficientMemory,
			want:   "free memory 8191 MiB below request 8192 MiB (total 24576 MiB)",
		},
		{
			name:   "insufficient without reserved: no total",
			sample: sample(reading(15873, 0), reading(8191, 0), nil),
			reason: scheduling.ReasonInsufficientMemory,
			want:   "free memory 8191 MiB below request 8192 MiB",
		},
		{
			name:   "insufficient without used: no total",
			sample: sample(nil, reading(100, 0), reading(512, 0)),
			reason: scheduling.ReasonInsufficientMemory,
			want:   "free memory 100 MiB below request 8192 MiB",
		},
		{
			name:   "stale free memory",
			sample: sample(nil, reading(40960, 3*time.Minute), nil),
			reason: scheduling.ReasonStaleTelemetry,
			want:   "free memory is 3m0s old, limit 2m0s",
		},
		{
			name:   "future free memory",
			sample: sample(nil, reading(40960, -10*time.Second), nil),
			reason: scheduling.ReasonFutureTelemetry,
			want:   "free memory observed 10s in the future",
		},
		{
			name:   "invalid free memory",
			sample: sample(nil, reading(-1, 0), nil),
			reason: scheduling.ReasonInvalidTelemetry,
			want:   "invalid memory free value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rejectionDetail(scheduling.Candidate{Sample: tt.sample}, tt.reason, 1, req, testNow)
			if got != tt.want {
				t.Fatalf("rejectionDetail() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNoSelectionCause(t *testing.T) {
	tests := []struct {
		name       string
		candidates int
		reasons    map[string]int
		want       string
	}{
		{name: "no candidates", candidates: 0, want: CauseNoCandidates},
		{
			name:       "telemetry only",
			candidates: 3,
			reasons: map[string]int{
				scheduling.ReasonMissingTelemetry: 1,
				scheduling.ReasonStaleTelemetry:   1,
				scheduling.ReasonDuplicateGPU:     1,
			},
			want: CauseTelemetryUnavailable,
		},
		{
			name:       "identity problems count as telemetry",
			candidates: 1,
			reasons:    map[string]int{scheduling.ReasonInvalidIdentity: 1},
			want:       CauseTelemetryUnavailable,
		},
		{
			name:       "limits only",
			candidates: 2,
			reasons: map[string]int{
				scheduling.ReasonTemperatureExceeded: 1,
				scheduling.ReasonUtilizationExceeded: 1,
			},
			want: CauseLimitsExceeded,
		},
		{
			name:       "insufficient memory counts as a limit",
			candidates: 2,
			reasons: map[string]int{
				scheduling.ReasonInsufficientMemory:  1,
				scheduling.ReasonTemperatureExceeded: 1,
			},
			want: CauseLimitsExceeded,
		},
		{
			name:       "unknown memory capacity counts as telemetry",
			candidates: 2,
			reasons: map[string]int{
				scheduling.ReasonUnknownMemoryCapacity: 1,
				scheduling.ReasonStaleTelemetry:        1,
			},
			want: CauseTelemetryUnavailable,
		},
		{
			name:       "unknown and insufficient memory are mixed",
			candidates: 2,
			reasons: map[string]int{
				scheduling.ReasonUnknownMemoryCapacity: 1,
				scheduling.ReasonInsufficientMemory:    1,
			},
			want: CauseMixed,
		},
		{
			name:       "mixed",
			candidates: 2,
			reasons: map[string]int{
				scheduling.ReasonFutureTelemetry:     1,
				scheduling.ReasonUtilizationExceeded: 1,
			},
			want: CauseMixed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := noSelectionCause(tt.candidates, tt.reasons); got != tt.want {
				t.Fatalf("noSelectionCause() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBundledFixturesCoverCauses keeps one fixture per cause.
