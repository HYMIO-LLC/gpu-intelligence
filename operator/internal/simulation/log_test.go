package simulation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// capacityWord matches names that suggest memory or free capacity.
// Since the Week 8 capacity model only the names in allowedCapacity
// may use them.
var capacityWord = regexp.MustCompile(`(?i)memory|mib|capacity|free|avail|alloc|reserv`)

// allowedCapacity lists the report fields and log keys that may name
// memory: the requested amount and the free reading that admitted a
// GPU. Used and reserved memory never appear.
var allowedCapacity = map[string]bool{
	"RankedGPU.MemoryFreeMiB": true,
	keyMemoryRequest:          true,
}

// Log keys used by several assertions.
const (
	keySelectedNode     = "selectedNode"
	keyMargin           = "margin"
	keyNoSelectionCause = "noSelectionCause"
	keyTopGroup         = "topGroup"
	keyMemoryRequest    = "memoryRequestMiB"
)

func loadReport(t *testing.T, name string) Report {
	t.Helper()
	f, err := Load(filepath.Join("testdata", "fixtures", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return runFixture(t, f)
}

func logMap(t *testing.T, r Report) map[string]any {
	t.Helper()
	kv := r.LogValues()
	if len(kv)%2 != 0 {
		t.Fatalf("LogValues() has odd length %d", len(kv))
	}
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			t.Fatalf("LogValues()[%d] = %v, want string key", i, kv[i])
		}
		if _, dup := m[key]; dup {
			t.Fatalf("LogValues() repeats key %q", key)
		}
		m[key] = kv[i+1]
	}
	return m
}

func TestLogValues(t *testing.T) {
	tests := []struct {
		fixture string
		want    map[string]any
		absent  []string
	}{
		{
			fixture: "hotspot-rack",
			want: map[string]any{
				"found": true, "candidates": 24, "eligible": 16, "rejected": 8,
				keySelectedNode: "rack-c-node-2", "selectedGPU": "GPU-c2-0", "score": 86.0,
				"runnerUpNode": "rack-c-node-2", "runnerUpGPU": "GPU-c2-2",
				keyMargin: 3.5, keyTopGroup: 1,
				"scoreTolerance": 0.0, "tieBreakKeySet": false,
			},
			absent: []string{keyNoSelectionCause},
		},
		{
			fixture: "lexical-tie",
			want: map[string]any{
				keySelectedNode: "gpu-node-10", "runnerUpGPU": "GPU-9", keyMargin: 0.0, keyTopGroup: 3,
			},
		},
		{
			fixture: "single-node",
			want:    map[string]any{keyMargin: 1.4, keyMemoryRequest: 0.0}, // 68.5 − 67.1, rounded to 1e-6
		},
		{
			fixture: "telemetry-outage",
			want: map[string]any{
				"found": false, "eligible": 0, "rejected": 10,
				keyNoSelectionCause: CauseTelemetryUnavailable,
			},
			absent: []string{keySelectedNode, "selectedGPU", "score", "runnerUpNode", keyMargin, keyTopGroup},
		},
		{
			fixture: "memory-capacity",
			want: map[string]any{
				keyMemoryRequest: 8192.0, keySelectedNode: "mem-node-2", keyMargin: 7.0,
			},
		},
		{
			fixture: "memory-exhausted",
			want: map[string]any{
				keyMemoryRequest:    40960.0,
				keyNoSelectionCause: CauseLimitsExceeded,
			},
		},
		{
			fixture: "empty-cluster",
			want:    map[string]any{"candidates": 0, keyNoSelectionCause: CauseNoCandidates},
		},
	}

	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			r := loadReport(t, tt.fixture)
			got := logMap(t, r)

			if got["fixture"] != tt.fixture || got["evaluatedAt"] != "2026-10-29T12:00:00Z" {
				t.Errorf("fixture/evaluatedAt = %v / %v", got["fixture"], got["evaluatedAt"])
			}
			if !reflect.DeepEqual(got["reasons"], r.Reasons) {
				t.Errorf("reasons = %v, want %v", got["reasons"], r.Reasons)
			}
			for k, want := range tt.want {
				if !reflect.DeepEqual(got[k], want) {
					t.Errorf("%s = %#v, want %#v", k, got[k], want)
				}
			}
			for _, k := range tt.absent {
				if _, ok := got[k]; ok {
					t.Errorf("unexpected key %q = %v", k, got[k])
				}
			}
		})
	}
}

// TestLogValuesBounded checks that the number of log keys does not grow
// with cluster size: no per-GPU lists in a log line. The bound is 17
// since memoryRequestMiB was added in Week 8, and 18 with a current
// placement (currentKept, Week 10).
func TestLogValuesBounded(t *testing.T) {
	for _, f := range loadBundledFixtures(t) {
		r := runFixture(t, f)
		bound := 17
		if f.Request.CurrentPlacement != nil {
			bound = 18
		}
		if n := len(r.LogValues()) / 2; n > bound {
			t.Errorf("%s: %d log keys, want at most %d", f.Name, n, bound)
		}
		for k, v := range logMap(t, r) {
			switch v.(type) {
			case string, bool, int, float64, map[string]int:
			default:
				t.Errorf("%s: key %q has unexpected type %T", f.Name, k, v)
			}
		}
	}
}

func TestLogValuesWithSlog(t *testing.T) {
	r := loadReport(t, "heat-wave-no-eligible")

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info(DecisionLogMessage, r.LogValues()...)

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("slog output is not one JSON object: %v\n%s", err, buf.String())
	}
	if line["msg"] != DecisionLogMessage || line["noSelectionCause"] != CauseMixed ||
		line["reasons"].(map[string]any)["TemperatureExceeded"] != 5.0 {
		t.Fatalf("slog line = %v", line)
	}
	if strings.Contains(buf.String(), "!BADKEY") {
		t.Fatalf("slog reported a malformed key/value list: %s", buf.String())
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
func TestBundledFixturesCoverCauses(t *testing.T) {
	seen := map[string]string{}
	for _, f := range loadBundledFixtures(t) {
		r := runFixture(t, f)
		if r.Found != (r.NoSelectionCause == "") {
			t.Fatalf("%s: Found=%v with cause %q", f.Name, r.Found, r.NoSelectionCause)
		}
		if r.NoSelectionCause != "" {
			seen[r.NoSelectionCause] = f.Name
		}
	}
	for _, c := range []string{CauseNoCandidates, CauseTelemetryUnavailable, CauseLimitsExceeded, CauseMixed} {
		if seen[c] == "" {
			t.Errorf("no bundled fixture ends with cause %s", c)
		}
	}
}

// TestCapacityOutputLimited enforces "no misleading capacity numbers":
// only allowedCapacity fields and log keys name memory, and
// memoryUsedMiB values from the fixtures never appear in any output
// format, because used memory never decides admission.
func TestCapacityOutputLimited(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Report](),
		reflect.TypeFor[RankedGPU](),
		reflect.TypeFor[RejectedGPU](),
		reflect.TypeFor[Expectation](),
	} {
		for field := range typ.Fields() {
			if allowedCapacity[typ.Name()+"."+field.Name] {
				continue
			}
			if capacityWord.MatchString(field.Name) || capacityWord.MatchString(field.Tag.Get("json")) {
				t.Errorf("%s.%s suggests capacity", typ.Name(), field.Name)
			}
		}
	}

	for _, f := range loadBundledFixtures(t) {
		r := runFixture(t, f)

		for k := range logMap(t, r) {
			if !allowedCapacity[k] && capacityWord.MatchString(k) {
				t.Errorf("%s: log key %q suggests capacity", f.Name, k)
			}
		}

		var text, js, logLine bytes.Buffer
		if err := WriteText(&text, r); err != nil {
			t.Fatal(err)
		}
		if err := WriteJSON(&js, r); err != nil {
			t.Fatal(err)
		}
		slog.New(slog.NewJSONHandler(&logLine, nil)).Info(DecisionLogMessage, r.LogValues()...)

		for _, n := range f.Nodes {
			for _, g := range n.GPUs {
				if g.MemoryUsedMiB == nil {
					continue
				}
				v := float64(*g.MemoryUsedMiB.Value)
				if math.IsNaN(v) || math.IsInf(v, 0) || v < 1000 {
					continue // too short to search for without false positives
				}
				needle := fmt.Sprintf("%g", v)
				for name, out := range map[string]string{
					"text": text.String(), "json": js.String(), "log": logLine.String(),
				} {
					if strings.Contains(out, needle) {
						t.Errorf("%s: %s output contains memory value %s", f.Name, name, needle)
					}
				}
			}
		}
	}
}
