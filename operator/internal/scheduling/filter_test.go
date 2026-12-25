package scheduling

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

var testNow = time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)

const (
	nodeA = "node-a"
	nodeB = "node-b"
	gpu1  = "GPU-1"

	// A GPU UUID belongs to one Node; GPUs on other Nodes get their own.
	gpuB1 = "GPU-b1"
	gpuC1 = "GPU-c1"

	testKey = "pod-1"
)

func validRequest() Request {
	return Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
	}
}

// gpu builds a candidate whose readings were observed at testNow.
func gpu(node, uuid string, temp, util float64) Candidate {
	return Candidate{Sample: telemetry.Sample{
		NodeName:           node,
		GPUUUID:            uuid,
		TemperatureCelsius: &telemetry.Reading{Value: temp, ObservedAt: testNow},
		UtilizationPercent: &telemetry.Reading{Value: util, ObservedAt: testNow},
	}}
}

func withTemp(c Candidate, r *telemetry.Reading) Candidate {
	c.Sample.TemperatureCelsius = r
	return c
}

func withUtil(c Candidate, r *telemetry.Reading) Candidate {
	c.Sample.UtilizationPercent = r
	return c
}

func eligibleIDs(cs []Candidate) []string {
	ids := make([]string, 0, len(cs))
	for _, c := range cs {
		ids = append(ids, c.Sample.NodeName+"/"+c.Sample.GPUUUID)
	}
	return ids
}

func TestRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Request)
		wantErr bool
	}{
		{name: "valid", mutate: func(*Request) {}},
		{name: "temperature at lower bound", mutate: func(r *Request) { r.MaxTemperatureCelsius = 1 }},
		{name: "temperature at upper bound", mutate: func(r *Request) { r.MaxTemperatureCelsius = 120 }},
		{name: "temperature below range", mutate: func(r *Request) { r.MaxTemperatureCelsius = 0.5 }, wantErr: true},
		{name: "temperature above range", mutate: func(r *Request) { r.MaxTemperatureCelsius = 120.1 }, wantErr: true},
		{name: "temperature NaN", mutate: func(r *Request) { r.MaxTemperatureCelsius = math.NaN() }, wantErr: true},
		{name: "temperature +Inf", mutate: func(r *Request) { r.MaxTemperatureCelsius = math.Inf(1) }, wantErr: true},
		{name: "utilization at upper bound", mutate: func(r *Request) { r.MaxUtilizationPercent = 100 }},
		{name: "utilization zero", mutate: func(r *Request) { r.MaxUtilizationPercent = 0 }, wantErr: true},
		{name: "utilization negative", mutate: func(r *Request) { r.MaxUtilizationPercent = -1 }, wantErr: true},
		{name: "utilization above 100", mutate: func(r *Request) { r.MaxUtilizationPercent = 100.5 }, wantErr: true},
		{name: "utilization NaN", mutate: func(r *Request) { r.MaxUtilizationPercent = math.NaN() }, wantErr: true},
		{name: "utilization -Inf", mutate: func(r *Request) { r.MaxUtilizationPercent = math.Inf(-1) }, wantErr: true},
		{name: "max age zero", mutate: func(r *Request) { r.MaxTelemetryAge = 0 }, wantErr: true},
		{name: "max age negative", mutate: func(r *Request) { r.MaxTelemetryAge = -time.Second }, wantErr: true},
		{name: "zero request", mutate: func(r *Request) { *r = Request{} }, wantErr: true},
		{name: "tie-break key without tolerance", mutate: func(r *Request) { r.TieBreakKey = testKey }},
		{name: "tolerance with key", mutate: func(r *Request) { r.TieBreakKey, r.ScoreTolerance = testKey, 2.5 }},
		{name: "tolerance at upper bound", mutate: func(r *Request) { r.TieBreakKey, r.ScoreTolerance = testKey, 10 }},
		{name: "tolerance above range", mutate: func(r *Request) { r.TieBreakKey, r.ScoreTolerance = testKey, 10.001 }, wantErr: true},
		{name: "tolerance negative", mutate: func(r *Request) { r.TieBreakKey, r.ScoreTolerance = testKey, -0.1 }, wantErr: true},
		{name: "tolerance NaN", mutate: func(r *Request) { r.TieBreakKey, r.ScoreTolerance = testKey, math.NaN() }, wantErr: true},
		{name: "tolerance +Inf", mutate: func(r *Request) { r.TieBreakKey, r.ScoreTolerance = testKey, math.Inf(1) }, wantErr: true},
		{name: "tolerance without key", mutate: func(r *Request) { r.ScoreTolerance = 1 }, wantErr: true},
		{name: "memory request zero", mutate: func(r *Request) { r.MemoryRequestMiB = 0 }},
		{name: "memory request fractional", mutate: func(r *Request) { r.MemoryRequestMiB = 0.5 }},
		{name: "memory request at upper bound", mutate: func(r *Request) { r.MemoryRequestMiB = MaxMemoryRequestMiB }},
		{name: "memory request above 1 TiB", mutate: func(r *Request) { r.MemoryRequestMiB = MaxMemoryRequestMiB + 1 }, wantErr: true},
		{name: "memory request in bytes", mutate: func(r *Request) { r.MemoryRequestMiB = 8 << 30 }, wantErr: true},
		{name: "memory request negative", mutate: func(r *Request) { r.MemoryRequestMiB = -1 }, wantErr: true},
		{name: "memory request NaN", mutate: func(r *Request) { r.MemoryRequestMiB = math.NaN() }, wantErr: true},
		{name: "memory request +Inf", mutate: func(r *Request) { r.MemoryRequestMiB = math.Inf(1) }, wantErr: true},
		{name: "memory request -Inf", mutate: func(r *Request) { r.MemoryRequestMiB = math.Inf(-1) }, wantErr: true},
		{name: "current placement", mutate: func(r *Request) { r.CurrentPlacement = Placement{nodeA, gpu1} }},
		{name: "current placement without GPU", mutate: func(r *Request) { r.CurrentPlacement = Placement{NodeName: nodeA} }, wantErr: true},
		{name: "current placement without Node", mutate: func(r *Request) { r.CurrentPlacement = Placement{GPUUUID: gpu1} }, wantErr: true},
		{name: "current placement padded Node", mutate: func(r *Request) { r.CurrentPlacement = Placement{" node-a", gpu1} }, wantErr: true},
		{name: "current placement padded GPU", mutate: func(r *Request) { r.CurrentPlacement = Placement{nodeA, "GPU-1 "} }, wantErr: true},
		{name: "current placement blank GPU", mutate: func(r *Request) { r.CurrentPlacement = Placement{nodeA, " "} }, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := validRequest()
			tt.mutate(&req)

			err := req.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr = %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Validate() error = %v, want wrapping ErrInvalidRequest", err)
			}
		})
	}
}

func TestFilterInvalidRequest(t *testing.T) {
	req := validRequest()
	req.MaxTelemetryAge = 0

	result, err := Filter([]Candidate{gpu(nodeA, gpu1, 60, 10)}, req, testNow)
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Filter() error = %v, want ErrInvalidRequest", err)
	}
	if len(result.Eligible) != 0 || len(result.Rejections) != 0 {
		t.Fatalf("Filter() result = %+v, want empty on error", result)
	}
}

func TestFilterSingleCandidate(t *testing.T) {
	base := gpu(nodeA, gpu1, 60, 50)
	req := validRequest()

	tests := []struct {
		name       string
		candidate  Candidate
		wantReason string // empty means eligible
	}{
		{name: "healthy", candidate: base},
		{name: "temperature equals limit", candidate: gpu(nodeA, gpu1, 80, 50)},
		{name: "utilization equals limit", candidate: gpu(nodeA, gpu1, 60, 90)},
		{name: "zero utilization", candidate: gpu(nodeA, gpu1, 60, 0)},
		{
			name: "age equals max age",
			candidate: withTemp(base, &telemetry.Reading{
				Value: 60, ObservedAt: testNow.Add(-2 * time.Minute),
			}),
		},
		{
			name: "memory reading absent is allowed",
			candidate: func() Candidate {
				c := base
				c.Sample.MemoryUsedMiB = nil
				return c
			}(),
		},
		{
			name:       "missing node name",
			candidate:  gpu("", gpu1, 60, 50),
			wantReason: ReasonInvalidIdentity,
		},
		{
			name:       "missing GPU UUID",
			candidate:  gpu(nodeA, "", 60, 50),
			wantReason: ReasonInvalidIdentity,
		},
		{
			name:       "whitespace-only node name",
			candidate:  gpu(" ", gpu1, 60, 50),
			wantReason: ReasonInvalidIdentity,
		},
		{
			name:       "whitespace-only GPU UUID",
			candidate:  gpu(nodeA, "\t", 60, 50),
			wantReason: ReasonInvalidIdentity,
		},
		{
			name:       "node name with trailing space",
			candidate:  gpu(nodeA+" ", gpu1, 60, 50),
			wantReason: ReasonInvalidIdentity,
		},
		{
			name:       "GPU UUID with leading newline",
			candidate:  gpu(nodeA, "\n"+gpu1, 60, 50),
			wantReason: ReasonInvalidIdentity,
		},
		{
			name:      "inner space is allowed",
			candidate: gpu("node a", gpu1, 60, 50),
		},
		{
			name:       "missing temperature",
			candidate:  withTemp(base, nil),
			wantReason: ReasonMissingTelemetry,
		},
		{
			name:       "missing utilization",
			candidate:  withUtil(base, nil),
			wantReason: ReasonMissingTelemetry,
		},
		{
			name:       "temperature NaN",
			candidate:  withTemp(base, &telemetry.Reading{Value: math.NaN(), ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "temperature +Inf",
			candidate:  withTemp(base, &telemetry.Reading{Value: math.Inf(1), ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "utilization -Inf",
			candidate:  withUtil(base, &telemetry.Reading{Value: math.Inf(-1), ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "utilization above 100",
			candidate:  withUtil(base, &telemetry.Reading{Value: 101, ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "utilization negative",
			candidate:  withUtil(base, &telemetry.Reading{Value: -1, ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "temperature below absolute zero",
			candidate:  withTemp(base, &telemetry.Reading{Value: -300, ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "zero timestamp",
			candidate:  withTemp(base, &telemetry.Reading{Value: 60}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name: "invalid optional memory reading",
			candidate: func() Candidate {
				c := base
				c.Sample.MemoryUsedMiB = &telemetry.Reading{Value: math.NaN(), ObservedAt: testNow}
				return c
			}(),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name: "invalid free memory reading",
			candidate: func() Candidate {
				c := base
				c.Sample.MemoryFreeMiB = &telemetry.Reading{Value: -1, ObservedAt: testNow}
				return c
			}(),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name: "invalid reserved memory reading",
			candidate: func() Candidate {
				c := base
				c.Sample.MemoryReservedMiB = &telemetry.Reading{Value: math.Inf(1), ObservedAt: testNow}
				return c
			}(),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name: "free memory reading without timestamp",
			candidate: func() Candidate {
				c := base
				c.Sample.MemoryFreeMiB = &telemetry.Reading{Value: 1024}
				return c
			}(),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name: "temperature from the future",
			candidate: withTemp(base, &telemetry.Reading{
				Value: 60, ObservedAt: testNow.Add(time.Nanosecond),
			}),
			wantReason: ReasonFutureTelemetry,
		},
		{
			name: "utilization from the future",
			candidate: withUtil(base, &telemetry.Reading{
				Value: 50, ObservedAt: testNow.Add(time.Minute),
			}),
			wantReason: ReasonFutureTelemetry,
		},
		{
			name: "temperature stale",
			candidate: withTemp(base, &telemetry.Reading{
				Value: 60, ObservedAt: testNow.Add(-2*time.Minute - time.Nanosecond),
			}),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name: "utilization stale",
			candidate: withUtil(base, &telemetry.Reading{
				Value: 50, ObservedAt: testNow.Add(-time.Hour),
			}),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name: "stale but cool still rejected",
			candidate: withTemp(base, &telemetry.Reading{
				Value: 20, ObservedAt: testNow.Add(-10 * time.Minute),
			}),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name:       "overheated",
			candidate:  gpu(nodeA, gpu1, 80.01, 50),
			wantReason: ReasonTemperatureExceeded,
		},
		{
			name:       "overloaded",
			candidate:  gpu(nodeA, gpu1, 60, 90.01),
			wantReason: ReasonUtilizationExceeded,
		},
		{
			name:       "overheated and overloaded reports temperature first",
			candidate:  gpu(nodeA, gpu1, 95, 99),
			wantReason: ReasonTemperatureExceeded,
		},
		{
			name:       "invalid identity reported before missing telemetry",
			candidate:  withTemp(gpu("", "", 60, 50), nil),
			wantReason: ReasonInvalidIdentity,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := Filter([]Candidate{tt.candidate}, req, testNow)
			if err != nil {
				t.Fatalf("Filter() unexpected error: %v", err)
			}

			if tt.wantReason == "" {
				if len(result.Eligible) != 1 || len(result.Rejections) != 0 {
					t.Fatalf("Filter() = %+v, want candidate eligible", result)
				}
				return
			}

			if len(result.Eligible) != 0 || len(result.Rejections) != 1 {
				t.Fatalf("Filter() = %+v, want one rejection", result)
			}
			got := result.Rejections[0]
			want := Rejection{
				NodeName: tt.candidate.Sample.NodeName,
				GPUUUID:  tt.candidate.Sample.GPUUUID,
				Reason:   tt.wantReason,
			}
			if got != want {
				t.Fatalf("Rejection = %+v, want %+v", got, want)
			}
		})
	}
}

func TestFilterEmptyInput(t *testing.T) {
	for _, candidates := range [][]Candidate{nil, {}} {
		result, err := Filter(candidates, validRequest(), testNow)
		if err != nil {
			t.Fatalf("Filter(%v) unexpected error: %v", candidates, err)
		}
		if len(result.Eligible) != 0 || len(result.Rejections) != 0 {
			t.Fatalf("Filter(%v) = %+v, want empty result", candidates, result)
		}
	}
}

func TestFilterDuplicateGPUIdentity(t *testing.T) {
	stale := withTemp(gpu(nodeA, gpu1, 60, 10), &telemetry.Reading{
		Value: 60, ObservedAt: testNow.Add(-time.Hour),
	})

	candidates := []Candidate{
		gpu(nodeA, gpu1, 60, 10),
		stale,                     // same identity, conflicting snapshot
		gpu(nodeB, gpuB1, 60, 10), // distinct UUID on another node
		gpu("", "", 60, 10),
		gpu("", "", 60, 10), // empty identities are invalid, not duplicates
	}

	result, err := Filter(candidates, validRequest(), testNow)
	if err != nil {
		t.Fatalf("Filter() unexpected error: %v", err)
	}

	if got, want := eligibleIDs(result.Eligible), []string{"node-b/GPU-b1"}; !slices.Equal(got, want) {
		t.Fatalf("Eligible = %v, want %v", got, want)
	}

	want := []Rejection{
		{NodeName: "", GPUUUID: "", Reason: ReasonInvalidIdentity},
		{NodeName: "", GPUUUID: "", Reason: ReasonInvalidIdentity},
		{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonDuplicateGPU},
		{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonDuplicateGPU},
	}
	if !slices.Equal(result.Rejections, want) {
		t.Fatalf("Rejections = %+v, want %+v", result.Rejections, want)
	}
}

func TestFilterGPUOnSeveralNodes(t *testing.T) {
	tests := []struct {
		name           string
		candidates     []Candidate
		wantEligible   []string
		wantRejections []Rejection
	}{
		{
			name: "UUID on two nodes rejects both",
			candidates: []Candidate{
				gpu(nodeA, gpu1, 30, 0),
				gpu(nodeB, gpu1, 60, 50),
				gpu(nodeB, gpuB1, 60, 50),
			},
			wantEligible: []string{"node-b/GPU-b1"},
			wantRejections: []Rejection{
				{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
				{NodeName: nodeB, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
			},
		},
		{
			name: "UUID on three nodes",
			candidates: []Candidate{
				gpu(nodeA, gpu1, 30, 0),
				gpu(nodeB, gpu1, 30, 0),
				gpu("node-c", gpu1, 30, 0),
			},
			wantRejections: []Rejection{
				{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
				{NodeName: nodeB, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
				{NodeName: "node-c", GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
			},
		},
		{
			name: "duplicate copies keep DuplicateGPU, other node gets ConflictingGPUNode",
			candidates: []Candidate{
				gpu(nodeA, gpu1, 30, 0),
				gpu(nodeA, gpu1, 30, 0),
				gpu(nodeB, gpu1, 30, 0),
			},
			wantRejections: []Rejection{
				{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonDuplicateGPU},
				{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonDuplicateGPU},
				{NodeName: nodeB, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
			},
		},
		{
			name: "conflict is checked before telemetry",
			candidates: []Candidate{
				withTemp(gpu(nodeA, gpu1, 30, 0), nil),
				gpu(nodeB, gpu1, 95, 0),
			},
			wantRejections: []Rejection{
				{NodeName: nodeA, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
				{NodeName: nodeB, GPUUUID: gpu1, Reason: ReasonConflictingGPUNode},
			},
		},
		{
			name: "UUIDs differing only in case are different GPUs",
			candidates: []Candidate{
				gpu(nodeA, "GPU-abc", 30, 0),
				gpu(nodeB, "GPU-ABC", 30, 0),
			},
			wantEligible: []string{"node-a/GPU-abc", "node-b/GPU-ABC"},
		},
		{
			name: "invalid identity does not create a conflict",
			candidates: []Candidate{
				gpu(nodeA, gpu1, 30, 0),
				gpu(" "+nodeB, gpu1, 30, 0),
			},
			wantEligible: []string{nodeA + "/" + gpu1},
			wantRejections: []Rejection{
				{NodeName: " " + nodeB, GPUUUID: gpu1, Reason: ReasonInvalidIdentity},
			},
		},
		{
			name: "same node name is not a conflict",
			candidates: []Candidate{
				gpu(nodeA, gpu1, 30, 0),
				gpu(nodeA, "GPU-2", 30, 0),
			},
			wantEligible: []string{nodeA + "/" + gpu1, nodeA + "/GPU-2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, perm := range [][]Candidate{tt.candidates, reversed(tt.candidates)} {
				result, err := Filter(perm, validRequest(), testNow)
				if err != nil {
					t.Fatalf("Filter() unexpected error: %v", err)
				}
				if got := eligibleIDs(result.Eligible); !slices.Equal(got, tt.wantEligible) {
					t.Fatalf("Eligible = %v, want %v", got, tt.wantEligible)
				}
				if !slices.Equal(result.Rejections, tt.wantRejections) {
					t.Fatalf("Rejections = %+v, want %+v", result.Rejections, tt.wantRejections)
				}
			}
		})
	}
}

func TestFilterMixedSetSortedAndOrderIndependent(t *testing.T) {
	candidates := []Candidate{
		gpu("node-c", "GPU-c2", 60, 10),
		gpu(nodeA, "GPU-9", 95, 10), // overheated
		gpu(nodeB, gpuB1, 60, 95),   // overloaded
		gpu(nodeA, "GPU-2", 70, 30),
		withUtil(gpu(nodeB, "GPU-0", 60, 10), nil), // missing
		gpu(nodeA, "GPU-10", 50, 50),
	}

	wantEligible := []string{"node-a/GPU-10", "node-a/GPU-2", "node-c/GPU-c2"}
	wantRejections := []Rejection{
		{NodeName: nodeA, GPUUUID: "GPU-9", Reason: ReasonTemperatureExceeded},
		{NodeName: nodeB, GPUUUID: "GPU-0", Reason: ReasonMissingTelemetry},
		{NodeName: nodeB, GPUUUID: gpuB1, Reason: ReasonUtilizationExceeded},
	}

	for _, perm := range [][]Candidate{
		candidates,
		reversed(candidates),
		rotated(candidates, 2),
		rotated(reversed(candidates), 3),
	} {
		snapshot := slices.Clone(perm)

		result, err := Filter(perm, validRequest(), testNow)
		if err != nil {
			t.Fatalf("Filter() unexpected error: %v", err)
		}
		if got := eligibleIDs(result.Eligible); !slices.Equal(got, wantEligible) {
			t.Fatalf("Eligible = %v, want %v", got, wantEligible)
		}
		if !slices.Equal(result.Rejections, wantRejections) {
			t.Fatalf("Rejections = %+v, want %+v", result.Rejections, wantRejections)
		}
		if !slices.EqualFunc(perm, snapshot, func(a, b Candidate) bool {
			return a.Sample.NodeName == b.Sample.NodeName && a.Sample.GPUUUID == b.Sample.GPUUUID
		}) {
			t.Fatalf("Filter() modified its input slice")
		}
	}
}

func reversed(cs []Candidate) []Candidate {
	out := slices.Clone(cs)
	slices.Reverse(out)
	return out
}

func rotated(cs []Candidate, n int) []Candidate {
	n %= len(cs)
	return append(slices.Clone(cs[n:]), cs[:n]...)
}

// withMemory adds free and reserved memory readings observed at.
func withMemory(c Candidate, freeMiB float64, at time.Time) Candidate {
	c.Sample.MemoryFreeMiB = &telemetry.Reading{Value: freeMiB, ObservedAt: at}
	c.Sample.MemoryReservedMiB = &telemetry.Reading{Value: 512, ObservedAt: at}
	return c
}

func TestSelectMemoryCapacityReadingsKeepDecision(t *testing.T) {
	// Without a memory request, valid free and reserved readings do not
	// change eligibility, scores or the selected GPU, even when stale,
	// future-dated or zero.
	plain := []Candidate{
		gpu(nodeA, gpu1, 60, 50),
		gpu(nodeA, "GPU-2", 45, 10),
		gpu(nodeB, gpuB1, 70, 0),
		gpu(nodeB, "GPU-b2", 90, 10),
	}
	withReadings := []Candidate{
		withMemory(plain[0], 19968, testNow),
		withMemory(plain[1], 0, testNow.Add(-time.Hour)),
		withMemory(plain[2], 1024, testNow.Add(time.Minute)),
		withMemory(plain[3], 40960, testNow),
	}

	engine := DefaultEngine{}
	for _, req := range []Request{
		validRequest(),
		func() Request {
			r := validRequest()
			r.TieBreakKey = testKey
			r.ScoreTolerance = 5
			return r
		}(),
	} {
		want, err := engine.Select(plain, req, testNow)
		if err != nil {
			t.Fatalf("Select() unexpected error: %v", err)
		}
		got, err := engine.Select(withReadings, req, testNow)
		if err != nil {
			t.Fatalf("Select() unexpected error: %v", err)
		}
		if !want.Found {
			t.Fatal("baseline must select a GPU")
		}
		if got.Found != want.Found ||
			got.SelectedNode != want.SelectedNode ||
			got.SelectedGPU != want.SelectedGPU ||
			got.Score != want.Score ||
			!slices.Equal(got.Rejections, want.Rejections) {
			t.Fatalf("decision with memory readings = %+v, want %+v", got, want)
		}

		wantRanked := Rank(plain[:3], req)
		gotRanked := Rank(withReadings[:3], req)
		for i := range wantRanked {
			if gotRanked[i].Score != wantRanked[i].Score ||
				gotRanked[i].Candidate.Sample.GPUUUID != wantRanked[i].Candidate.Sample.GPUUUID {
				t.Fatalf("Rank()[%d] = %+v, want %+v", i, gotRanked[i], wantRanked[i])
			}
		}
	}
}

func TestFilterMemoryRequest(t *testing.T) {
	const request = 8192

	// fits has fresh readings and exactly the requested free memory.
	fits := withMemory(gpu(nodeA, gpu1, 60, 50), request, testNow)
	withFree := func(r *telemetry.Reading) Candidate {
		c := fits
		c.Sample.MemoryFreeMiB = r
		return c
	}

	tests := []struct {
		name       string
		candidate  Candidate
		wantReason string // empty means eligible
	}{
		{name: "free equal to request", candidate: fits},
		{name: "free above request", candidate: withFree(&telemetry.Reading{Value: 80000, ObservedAt: testNow})},
		{
			name:       "free one MiB below request",
			candidate:  withFree(&telemetry.Reading{Value: request - 1, ObservedAt: testNow}),
			wantReason: ReasonInsufficientMemory,
		},
		{
			name:       "free a fraction below request",
			candidate:  withFree(&telemetry.Reading{Value: request - 1e-9, ObservedAt: testNow}),
			wantReason: ReasonInsufficientMemory,
		},
		{
			name:       "zero free memory",
			candidate:  withFree(&telemetry.Reading{Value: 0, ObservedAt: testNow}),
			wantReason: ReasonInsufficientMemory,
		},
		{
			name:       "free missing",
			candidate:  withFree(nil),
			wantReason: ReasonUnknownMemoryCapacity,
		},
		{
			name:       "free future-dated",
			candidate:  withFree(&telemetry.Reading{Value: 80000, ObservedAt: testNow.Add(time.Nanosecond)}),
			wantReason: ReasonFutureTelemetry,
		},
		{
			name: "free at the age limit",
			candidate: withFree(&telemetry.Reading{
				Value: 80000, ObservedAt: testNow.Add(-2 * time.Minute),
			}),
		},
		{
			name: "free older than max age",
			candidate: withFree(&telemetry.Reading{
				Value: 80000, ObservedAt: testNow.Add(-2*time.Minute - time.Nanosecond),
			}),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name:       "stale and insufficient reports stale",
			candidate:  withFree(&telemetry.Reading{Value: 1, ObservedAt: testNow.Add(-time.Hour)}),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name:       "invalid free memory",
			candidate:  withFree(&telemetry.Reading{Value: math.NaN(), ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name: "used stale, free fresh",
			candidate: func() Candidate {
				c := fits
				c.Sample.MemoryUsedMiB = &telemetry.Reading{Value: 70000, ObservedAt: testNow.Add(-time.Hour)}
				return c
			}(),
		},
		{
			name: "reserved stale, free fresh",
			candidate: func() Candidate {
				c := fits
				c.Sample.MemoryReservedMiB = &telemetry.Reading{Value: 512, ObservedAt: testNow.Add(-time.Hour)}
				return c
			}(),
		},
		{
			name: "used and reserved missing",
			candidate: func() Candidate {
				c := fits
				c.Sample.MemoryUsedMiB, c.Sample.MemoryReservedMiB = nil, nil
				return c
			}(),
		},
		{
			name: "hot GPU with free missing reports temperature",
			candidate: func() Candidate {
				c := withMemory(gpu(nodeA, gpu1, 95, 50), 0, testNow)
				c.Sample.MemoryFreeMiB = nil
				return c
			}(),
			wantReason: ReasonTemperatureExceeded,
		},
		{
			name:       "busy GPU with insufficient memory reports utilization",
			candidate:  withMemory(gpu(nodeA, gpu1, 60, 99), 1, testNow),
			wantReason: ReasonUtilizationExceeded,
		},
		{
			name: "stale temperature with free missing reports stale",
			candidate: func() Candidate {
				c := withTemp(fits, &telemetry.Reading{Value: 60, ObservedAt: testNow.Add(-time.Hour)})
				c.Sample.MemoryFreeMiB = nil
				return c
			}(),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name:       "missing utilization with free missing reports missing telemetry",
			candidate:  withUtil(withFree(nil), nil),
			wantReason: ReasonMissingTelemetry,
		},
	}

	req := validRequest()
	req.MemoryRequestMiB = request

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := Filter([]Candidate{tt.candidate}, req, testNow)
			if err != nil {
				t.Fatalf("Filter() unexpected error: %v", err)
			}

			if tt.wantReason == "" {
				if len(result.Eligible) != 1 || len(result.Rejections) != 0 {
					t.Fatalf("Filter() = %+v, want eligible", result)
				}
				return
			}
			if len(result.Eligible) != 0 || len(result.Rejections) != 1 {
				t.Fatalf("Filter() = %+v, want one rejection", result)
			}
			if got := result.Rejections[0].Reason; got != tt.wantReason {
				t.Fatalf("reason = %s, want %s", got, tt.wantReason)
			}
		})
	}
}

func TestFilterMemoryRequestZeroSkipsCheck(t *testing.T) {
	// Request 0 keeps v0.2 behaviour: missing, stale, future and zero
	// free memory do not reject a GPU.
	candidates := []Candidate{
		gpu(nodeA, gpu1, 60, 50),
		withMemory(gpu(nodeA, "GPU-2", 60, 50), 0, testNow),
		withMemory(gpu(nodeB, gpuB1, 60, 50), 1024, testNow.Add(-time.Hour)),
		withMemory(gpu(nodeB, "GPU-b2", 60, 50), 1024, testNow.Add(time.Hour)),
	}

	result, err := Filter(candidates, validRequest(), testNow)
	if err != nil {
		t.Fatalf("Filter() unexpected error: %v", err)
	}
	if len(result.Eligible) != len(candidates) || len(result.Rejections) != 0 {
		t.Fatalf("Filter() = %+v, want all eligible", result)
	}
}

func TestSelectMemoryRequestDoesNotChangeScore(t *testing.T) {
	// Memory admits or rejects; it does not rank. The GPU with far more
	// free memory loses to the cooler, less busy one.
	roomy := withMemory(gpu(nodeA, gpu1, 70, 60), 80000, testNow)
	tight := withMemory(gpu(nodeB, gpuB1, 40, 10), 8192, testNow)
	short := withMemory(gpu(nodeB, "GPU-b2", 30, 0), 8191, testNow)

	req := validRequest()
	req.MemoryRequestMiB = 8192

	d, err := DefaultEngine{}.Select([]Candidate{roomy, tight, short}, req, testNow)
	if err != nil {
		t.Fatalf("Select() unexpected error: %v", err)
	}

	plain, err := DefaultEngine{}.Select([]Candidate{roomy, tight}, validRequest(), testNow)
	if err != nil {
		t.Fatalf("Select() unexpected error: %v", err)
	}

	if !d.Found || d.SelectedNode != nodeB || d.SelectedGPU != gpuB1 || d.Score != plain.Score {
		t.Fatalf("Select() = %+v, want %s/%s with score %v", d, nodeB, gpuB1, plain.Score)
	}
	wantRejections := []Rejection{{NodeName: nodeB, GPUUUID: "GPU-b2", Reason: ReasonInsufficientMemory}}
	if !slices.Equal(d.Rejections, wantRejections) {
		t.Fatalf("Rejections = %+v, want %+v", d.Rejections, wantRejections)
	}
}

func TestSelectMemoryRequestInputOrderIndependent(t *testing.T) {
	candidates := []Candidate{
		withMemory(gpu(nodeA, gpu1, 50, 20), 16384, testNow),
		withMemory(gpu(nodeA, "GPU-2", 50, 20), 4096, testNow),
		withMemory(gpu(nodeB, gpuB1, 50, 20), 16384, testNow),
		gpu(nodeB, "GPU-b2", 30, 0),
		withMemory(gpu(nodeB, "GPU-3", 45, 5), 16384, testNow.Add(-time.Hour)),
	}
	req := validRequest()
	req.MemoryRequestMiB = 8192
	req.TieBreakKey = testKey

	want, err := DefaultEngine{}.Select(candidates, req, testNow)
	if err != nil {
		t.Fatalf("Select() unexpected error: %v", err)
	}
	if !want.Found || len(want.Rejections) != 3 {
		t.Fatalf("Select() = %+v, want a selection and 3 rejections", want)
	}

	shuffled := slices.Clone(candidates)
	for i := range len(shuffled) * 4 {
		j, k := i%len(shuffled), (i*7+3)%len(shuffled)
		shuffled[j], shuffled[k] = shuffled[k], shuffled[j]

		got, err := DefaultEngine{}.Select(shuffled, req, testNow)
		if err != nil {
			t.Fatalf("Select() unexpected error: %v", err)
		}
		if got.Found != want.Found ||
			got.SelectedNode != want.SelectedNode ||
			got.SelectedGPU != want.SelectedGPU ||
			got.Score != want.Score ||
			!slices.Equal(got.Rejections, want.Rejections) {
			t.Fatalf("order %d: Select() = %+v, want %+v", i, got, want)
		}
	}
}

func withPeak(c Candidate, r *telemetry.Reading) Candidate {
	c.Sample.PeakTemperatureCelsius = r
	return c
}

func TestFilterPeakTemperature(t *testing.T) {
	tests := []struct {
		name       string
		candidate  Candidate
		wantReason string
	}{
		{
			name:      "no peak: limit on the temperature reading",
			candidate: gpu(nodeA, gpu1, 80, 10),
		},
		{
			name:      "peak equal to the limit passes",
			candidate: withPeak(gpu(nodeA, gpu1, 60, 10), &telemetry.Reading{Value: 80, ObservedAt: testNow}),
		},
		{
			name:       "spike above the limit, average below",
			candidate:  withPeak(gpu(nodeA, gpu1, 60, 10), &telemetry.Reading{Value: 80.5, ObservedAt: testNow}),
			wantReason: ReasonTemperatureExceeded,
		},
		{
			name:       "peak below an average above the limit still rejects",
			candidate:  withPeak(gpu(nodeA, gpu1, 81, 10), &telemetry.Reading{Value: 70, ObservedAt: testNow}),
			wantReason: ReasonTemperatureExceeded,
		},
		{
			name: "stale peak",
			candidate: withPeak(gpu(nodeA, gpu1, 60, 10),
				&telemetry.Reading{Value: 65, ObservedAt: testNow.Add(-3 * time.Minute)}),
			wantReason: ReasonStaleTelemetry,
		},
		{
			name: "future peak",
			candidate: withPeak(gpu(nodeA, gpu1, 60, 10),
				&telemetry.Reading{Value: 65, ObservedAt: testNow.Add(time.Second)}),
			wantReason: ReasonFutureTelemetry,
		},
		{
			name:       "invalid peak",
			candidate:  withPeak(gpu(nodeA, gpu1, 60, 10), &telemetry.Reading{Value: math.NaN(), ObservedAt: testNow}),
			wantReason: ReasonInvalidTelemetry,
		},
		{
			name:       "peak alone does not replace a missing temperature reading",
			candidate:  withTemp(withPeak(gpu(nodeA, gpu1, 60, 10), &telemetry.Reading{Value: 65, ObservedAt: testNow}), nil),
			wantReason: ReasonMissingTelemetry,
		},
		{
			name: "utilization over the limit is reported after a hot peak",
			candidate: withPeak(gpu(nodeA, gpu1, 60, 95),
				&telemetry.Reading{Value: 85, ObservedAt: testNow}),
			wantReason: ReasonTemperatureExceeded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Filter([]Candidate{tt.candidate}, validRequest(), testNow)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantReason == "" {
				if len(got.Eligible) != 1 || len(got.Rejections) != 0 {
					t.Fatalf("got %+v, want eligible", got)
				}
				return
			}
			if len(got.Rejections) != 1 || got.Rejections[0].Reason != tt.wantReason {
				t.Fatalf("rejections = %+v, want %s", got.Rejections, tt.wantReason)
			}
		})
	}
}

// TestSelectPeakTemperatureDoesNotChangeScore checks that the score
// uses the average: the peak only decides eligibility.
func TestSelectPeakTemperatureDoesNotChangeScore(t *testing.T) {
	plain := gpu(nodeA, gpu1, 60, 20)
	peaked := withPeak(gpu(nodeA, gpu1, 60, 20), &telemetry.Reading{Value: 79, ObservedAt: testNow})

	want, err := NewEngine().Select([]Candidate{plain}, validRequest(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewEngine().Select([]Candidate{peaked}, validRequest(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Found || got.Score != want.Score {
		t.Fatalf("score with peak = %v (found %v), want %v", got.Score, got.Found, want.Score)
	}
}
