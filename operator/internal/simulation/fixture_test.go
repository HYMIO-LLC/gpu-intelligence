package simulation

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

var testNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

const (
	testNodeA = "node-a"
	testGPU0  = "GPU-0"
)

// validFixtureJSON is the smallest well-formed fixture. Tests derive
// invalid variants by replacing one fragment.
const validFixtureJSON = `{
  "name": "minimal",
  "evaluatedAt": "2026-10-29T12:00:00Z",
  "request": {"maxTemperatureCelsius": 80, "maxUtilizationPercent": 90, "maxTelemetryAge": "2m"},
  "nodes": [
    {"name": "node-a", "gpus": [
      {"uuid": "GPU-0",
       "temperatureCelsius": {"value": 40, "age": "15s"},
       "utilizationPercent": {"value": 20, "age": "15s"},
       "expect": {"score": 86}},
      {"uuid": "GPU-1", "expect": {"reason": "MissingTelemetry"}}
    ]}
  ],
  "expect": {"found": true, "selectedNode": "node-a", "selectedGPU": "GPU-0", "score": 86}
}`

func TestParseValid(t *testing.T) {
	f, err := Parse([]byte(validFixtureJSON))
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}

	if f.Name != "minimal" || !f.EvaluatedAt.Equal(testNow) {
		t.Fatalf("Parse() = {Name:%q EvaluatedAt:%v}", f.Name, f.EvaluatedAt)
	}

	wantRequest := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       2 * time.Minute,
	}
	if got := f.SchedulingRequest(); got != wantRequest {
		t.Fatalf("SchedulingRequest() = %+v, want %+v", got, wantRequest)
	}
}

// Fragments of validFixtureJSON replaced by several invalid variants.
const (
	nameFragment     = `"name": "minimal",`
	maxAgeFragment   = `"maxTelemetryAge": "2m"`
	tempReadFragment = `{"value": 40, "age": "15s"}`
	errInvalidJSON   = "invalid fixture JSON"
)

func TestParseInvalid(t *testing.T) {
	tests := []struct {
		name    string
		old     string
		new     string
		wantErr string
	}{
		{
			name:    "malformed JSON",
			old:     nameFragment,
			new:     `"name": "minimal"`,
			wantErr: errInvalidJSON,
		},
		{
			name:    "unknown field",
			old:     nameFragment,
			new:     `"name": "minimal", "nodez": [],`,
			wantErr: `unknown field "nodez"`,
		},
		{
			name:    "missing name",
			old:     nameFragment,
			new:     ``,
			wantErr: "fixture name is required",
		},
		{
			name:    "missing evaluatedAt",
			old:     `"evaluatedAt": "2026-10-29T12:00:00Z",`,
			new:     ``,
			wantErr: "evaluatedAt is required",
		},
		{
			name:    "evaluatedAt not RFC 3339",
			old:     `"2026-10-29T12:00:00Z"`,
			new:     `"2026-10-29 12:00"`,
			wantErr: errInvalidJSON,
		},
		{
			name:    "invalid request",
			old:     `"maxTemperatureCelsius": 80`,
			new:     `"maxTemperatureCelsius": 200`,
			wantErr: "request: invalid scheduling request",
		},
		{
			name:    "zero telemetry age",
			old:     maxAgeFragment,
			new:     `"maxTelemetryAge": "0s"`,
			wantErr: "MaxTelemetryAge must be positive",
		},
		{
			name:    "duration not a string",
			old:     maxAgeFragment,
			new:     `"maxTelemetryAge": 120`,
			wantErr: "duration must be a string",
		},
		{
			name:    "duration without unit",
			old:     maxAgeFragment,
			new:     `"maxTelemetryAge": "120"`,
			wantErr: "missing unit",
		},
		{
			name:    "unknown value string",
			old:     tempReadFragment,
			new:     `{"value": "hot", "age": "15s"}`,
			wantErr: `invalid metric value "hot"`,
		},
		{
			name:    "value not a number",
			old:     tempReadFragment,
			new:     `{"value": true, "age": "15s"}`,
			wantErr: errInvalidJSON,
		},
		{
			name:    "reading without value",
			old:     tempReadFragment,
			new:     `{"age": "15s"}`,
			wantErr: "nodes[0].gpus[0].temperatureCelsius: value is required",
		},
		{
			name:    "reading without timestamp",
			old:     tempReadFragment,
			new:     `{"value": 40}`,
			wantErr: "exactly one of age or observedAt is required",
		},
		{
			name:    "reading with age and observedAt",
			old:     tempReadFragment,
			new:     `{"value": 40, "age": "15s", "observedAt": "2026-10-29T12:00:00Z"}`,
			wantErr: "exactly one of age or observedAt is required",
		},
		{
			name:    "free memory without value",
			old:     tempReadFragment,
			new:     `{"value": 40, "age": "15s"}, "memoryFreeMiB": {"age": "15s"}`,
			wantErr: "nodes[0].gpus[0].memoryFreeMiB: value is required",
		},
		{
			name:    "reserved memory without timestamp",
			old:     tempReadFragment,
			new:     `{"value": 40, "age": "15s"}, "memoryReservedMiB": {"value": 512}`,
			wantErr: "nodes[0].gpus[0].memoryReservedMiB: exactly one of age or observedAt is required",
		},
		{
			name:    "GPU without expectation",
			old:     `"expect": {"reason": "MissingTelemetry"}`,
			new:     `"expect": {}`,
			wantErr: "nodes[0].gpus[1].expect: exactly one of reason or score is required",
		},
		{
			name:    "GPU with reason and score",
			old:     `"expect": {"reason": "MissingTelemetry"}`,
			new:     `"expect": {"reason": "MissingTelemetry", "score": 1}`,
			wantErr: "exactly one of reason or score is required",
		},
		{
			name:    "unknown reason",
			old:     `"MissingTelemetry"`,
			new:     `"NoData"`,
			wantErr: `unknown reason "NoData"`,
		},
		{
			name:    "score out of range",
			old:     `"expect": {"score": 86}`,
			new:     `"expect": {"score": 101}`,
			wantErr: "score must be within [0, 100]",
		},
		{
			name:    "selected GPU not eligible",
			old:     `"selectedGPU": "GPU-0"`,
			new:     `"selectedGPU": "GPU-1"`,
			wantErr: "selected GPU node-a/GPU-1 is not expected to be eligible",
		},
		{
			name:    "selected score mismatch",
			old:     `"selectedGPU": "GPU-0", "score": 86`,
			new:     `"selectedGPU": "GPU-0", "score": 70`,
			wantErr: "does not match the selected GPU score",
		},
		{
			name:    "found false with an eligible GPU",
			old:     `{"found": true, "selectedNode": "node-a", "selectedGPU": "GPU-0", "score": 86}`,
			new:     `{"found": false}`,
			wantErr: "found is false but a GPU is expected to be eligible",
		},
		{
			name:    "found false with a selection",
			old:     `"found": true`,
			new:     `"found": false`,
			wantErr: "selection must be empty when found is false",
		},
		{
			name:    "trailing data",
			old:     "\n}",
			new:     "\n} {}",
			wantErr: "trailing data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(validFixtureJSON, tt.old) {
				t.Fatalf("test fragment %q not found in validFixtureJSON", tt.old)
			}
			data := strings.Replace(validFixtureJSON, tt.old, tt.new, 1)

			_, err := Parse([]byte(data))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Parse() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseSelectionNotBest(t *testing.T) {
	data := strings.Replace(
		validFixtureJSON,
		`{"uuid": "GPU-1", "expect": {"reason": "MissingTelemetry"}}`,
		`{"uuid": "GPU-1", "expect": {"score": 90}}`,
		1,
	)

	_, err := Parse([]byte(data))
	if err == nil || !strings.Contains(err.Error(), "below the lowest top-group score 90") {
		t.Fatalf("Parse() error = %v, want selection-not-best error", err)
	}
}

func TestCandidates(t *testing.T) {
	const data = `{
  "name": "conversion",
  "evaluatedAt": "2026-10-29T12:00:00Z",
  "request": {"maxTemperatureCelsius": 80, "maxUtilizationPercent": 90, "maxTelemetryAge": "2m"},
  "nodes": [
    {"name": "node-b", "gpus": [
      {"uuid": "GPU-1",
       "temperatureCelsius": {"value": "NaN", "age": "-30s"},
       "utilizationPercent": {"value": "+Inf", "observedAt": "2026-10-29T11:00:00Z"},
       "memoryUsedMiB": {"value": "-Inf", "age": "1m30s"},
       "memoryFreeMiB": {"value": 19968, "age": "20s"},
       "memoryReservedMiB": {"value": 512, "observedAt": "2026-10-29T11:59:00Z"},
       "expect": {"reason": "InvalidTelemetry"}}
    ]},
    {"name": "node-a", "gpus": [
      {"uuid": "GPU-0", "utilizationPercent": {"value": 12.5, "age": "0s"},
       "expect": {"reason": "MissingTelemetry"}}
    ]}
  ],
  "expect": {"found": false}
}`

	f, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}

	got := f.Candidates()
	if len(got) != 2 {
		t.Fatalf("Candidates() returned %d candidates, want 2", len(got))
	}

	// File order is preserved; Filter is responsible for sorting.
	first, second := got[0].Sample, got[1].Sample
	if first.NodeName != "node-b" || first.GPUUUID != "GPU-1" ||
		second.NodeName != testNodeA || second.GPUUUID != testGPU0 {
		t.Fatalf("Candidates() order = %s/%s, %s/%s",
			first.NodeName, first.GPUUUID, second.NodeName, second.GPUUUID)
	}

	if v := first.TemperatureCelsius.Value; !math.IsNaN(v) {
		t.Errorf("temperature = %v, want NaN", v)
	}
	if at := first.TemperatureCelsius.ObservedAt; !at.Equal(testNow.Add(30 * time.Second)) {
		t.Errorf("negative age ObservedAt = %v, want 30s after evaluatedAt", at)
	}
	if v := first.UtilizationPercent.Value; !math.IsInf(v, 1) {
		t.Errorf("utilization = %v, want +Inf", v)
	}
	if at := first.UtilizationPercent.ObservedAt; !at.Equal(testNow.Add(-time.Hour)) {
		t.Errorf("absolute ObservedAt = %v, want 11:00", at)
	}
	if r := first.MemoryUsedMiB; !math.IsInf(r.Value, -1) ||
		!r.ObservedAt.Equal(testNow.Add(-90*time.Second)) {
		t.Errorf("memory = %+v, want -Inf observed 90s ago", r)
	}

	if r := first.MemoryFreeMiB; r == nil || r.Value != 19968 ||
		!r.ObservedAt.Equal(testNow.Add(-20*time.Second)) {
		t.Errorf("free memory = %+v, want 19968 observed 20s ago", r)
	}
	if r := first.MemoryReservedMiB; r == nil || r.Value != 512 ||
		!r.ObservedAt.Equal(testNow.Add(-time.Minute)) {
		t.Errorf("reserved memory = %+v, want 512 observed at 11:59", r)
	}

	if second.TemperatureCelsius != nil || second.MemoryUsedMiB != nil ||
		second.MemoryFreeMiB != nil || second.MemoryReservedMiB != nil {
		t.Errorf("omitted readings must be nil, got %+v", second)
	}
	if r := second.UtilizationPercent; r.Value != 12.5 || !r.ObservedAt.Equal(testNow) {
		t.Errorf("utilization = %+v, want 12.5 observed at evaluatedAt", r)
	}

	// Each call returns independent readings.
	got[1].Sample.UtilizationPercent.Value = 99
	if v := f.Candidates()[1].Sample.UtilizationPercent.Value; v != 12.5 {
		t.Errorf("Candidates() shares readings between calls: got %v", v)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()

	valid := filepath.Join(dir, "valid.json")
	if err := os.WriteFile(valid, []byte(validFixtureJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(valid); err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(invalid); err == nil || !strings.Contains(err.Error(), invalid) {
		t.Fatalf("Load() error = %v, want it to name the file", err)
	}

	oversized := filepath.Join(dir, "oversized.json")
	if err := os.WriteFile(oversized, make([]byte, maxFixtureBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(oversized); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Load() error = %v, want size limit error", err)
	}

	_, err := Load(filepath.Join(dir, "missing.json"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load() error = %v, want os.ErrNotExist", err)
	}
}
