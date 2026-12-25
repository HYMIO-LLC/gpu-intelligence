package scheduling

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPlacementSpecRequest(t *testing.T) {
	const uid = "uid-1"
	zero, need := int64(0), int64(8192)
	temp, util := 75.0, 60.0

	tests := []struct {
		name        string
		spec        PlacementSpec
		fallbackKey string
		want        Request
		wantErr     string
	}{
		{
			name:    "memory need omitted",
			spec:    PlacementSpec{},
			wantErr: "MemoryRequestMiB is required",
		},
		{
			name: "explicit no memory requirement takes defaults",
			spec: PlacementSpec{MemoryRequestMiB: &zero},
			want: Request{
				MaxTemperatureCelsius: 80,
				MaxUtilizationPercent: 90,
				MaxTelemetryAge:       2 * time.Minute,
			},
		},
		{
			name: "every field set",
			spec: PlacementSpec{
				MemoryRequestMiB:      &need,
				MaxTemperatureCelsius: &temp,
				MaxUtilizationPercent: &util,
				MaxTelemetryAge:       time.Minute,
				ScoreTolerance:        2,
				TieBreakKey:           "default/job-1",
				CurrentPlacement:      Placement{nodeA, gpu1},
			},
			fallbackKey: uid,
			want: Request{
				MaxTemperatureCelsius: 75,
				MaxUtilizationPercent: 60,
				MaxTelemetryAge:       time.Minute,
				TieBreakKey:           "default/job-1",
				ScoreTolerance:        2,
				MemoryRequestMiB:      8192,
				CurrentPlacement:      Placement{nodeA, gpu1},
			},
		},
		{
			name:        "fallback key allows a tolerance",
			spec:        PlacementSpec{MemoryRequestMiB: &zero, ScoreTolerance: 2},
			fallbackKey: uid,
			want: Request{
				MaxTemperatureCelsius: 80,
				MaxUtilizationPercent: 90,
				MaxTelemetryAge:       2 * time.Minute,
				TieBreakKey:           uid,
				ScoreTolerance:        2,
			},
		},
		{
			name:    "tolerance without any key",
			spec:    PlacementSpec{MemoryRequestMiB: &zero, ScoreTolerance: 2},
			wantErr: "requires a TieBreakKey",
		},
		{
			name:    "negative memory need",
			spec:    PlacementSpec{MemoryRequestMiB: func() *int64 { v := int64(-1); return &v }()},
			wantErr: "MemoryRequestMiB must be within",
		},
		{
			name:    "explicit zero temperature limit is not replaced by the default",
			spec:    PlacementSpec{MemoryRequestMiB: &zero, MaxTemperatureCelsius: new(float64)},
			wantErr: "MaxTemperatureCelsius must be within",
		},
		{
			name:    "half placement",
			spec:    PlacementSpec{MemoryRequestMiB: &zero, CurrentPlacement: Placement{NodeName: nodeA}},
			wantErr: "CurrentPlacement",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.spec.Request(tt.fallbackKey)
			if tt.wantErr != "" {
				if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Request() error = %v, want ErrInvalidRequest containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("Request() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
