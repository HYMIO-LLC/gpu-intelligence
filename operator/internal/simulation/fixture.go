package simulation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// maxFixtureBytes bounds the size of a fixture file.
const maxFixtureBytes = 4 << 20

// knownReasons lists every rejection reason a fixture may expect.
var knownReasons = []string{
	scheduling.ReasonInvalidIdentity,
	scheduling.ReasonDuplicateGPU,
	scheduling.ReasonConflictingGPUNode,
	scheduling.ReasonMissingTelemetry,
	scheduling.ReasonInvalidTelemetry,
	scheduling.ReasonFutureTelemetry,
	scheduling.ReasonStaleTelemetry,
	scheduling.ReasonTemperatureExceeded,
	scheduling.ReasonUtilizationExceeded,
	scheduling.ReasonUnknownMemoryCapacity,
	scheduling.ReasonInsufficientMemory,
}

// Fixture is a reproducible, simulated multi-node GPU cluster snapshot
// together with a scheduling request and the outcome its author
// expects.
//
// Reading timestamps are usually ages relative to EvaluatedAt, so a
// fixture produces identical candidates on every run and every host.
// A fixture never reads kind Nodes, Prometheus or real GPUs, and its
// size is independent of the number of real cluster Nodes.
type Fixture struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	EvaluatedAt time.Time `json:"evaluatedAt"`
	Request     Request   `json:"request"`
	Nodes       []Node    `json:"nodes"`
	Expect      Outcome   `json:"expect"`
}

// Request mirrors scheduling.Request with a JSON duration string.
// TieBreakKey, ScoreTolerance, MemoryRequestMiB and CurrentPlacement
// are optional.
type Request struct {
	MaxTemperatureCelsius float64    `json:"maxTemperatureCelsius"`
	MaxUtilizationPercent float64    `json:"maxUtilizationPercent"`
	MaxTelemetryAge       Duration   `json:"maxTelemetryAge"`
	TieBreakKey           string     `json:"tieBreakKey,omitempty"`
	ScoreTolerance        float64    `json:"scoreTolerance,omitempty"`
	MemoryRequestMiB      float64    `json:"memoryRequestMiB,omitempty"`
	CurrentPlacement      *Placement `json:"currentPlacement,omitempty"`
}

// Placement mirrors scheduling.Placement.
type Placement struct {
	NodeName string `json:"nodeName"`
	GPUUUID  string `json:"gpuUUID"`
}

// Node groups the GPUs reported for one Kubernetes Node name.
// An empty Name is allowed so that fixtures can model bad identities.
type Node struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	GPUs []GPU  `json:"gpus"`
}

// GPU is one telemetry snapshot. A nil reading means the metric is
// unavailable. Repeating a UUID within a Node models duplicate samples.
// Memory readings are in MiB and optional. PeakTemperatureCelsius is
// optional and models a smoothed sample: TemperatureCelsius is then the
// window average.
type GPU struct {
	UUID                   string     `json:"uuid"`
	Note                   string     `json:"note,omitempty"`
	TemperatureCelsius     *Reading   `json:"temperatureCelsius,omitempty"`
	PeakTemperatureCelsius *Reading   `json:"peakTemperatureCelsius,omitempty"`
	UtilizationPercent     *Reading   `json:"utilizationPercent,omitempty"`
	MemoryUsedMiB          *Reading   `json:"memoryUsedMiB,omitempty"`
	MemoryFreeMiB          *Reading   `json:"memoryFreeMiB,omitempty"`
	MemoryReservedMiB      *Reading   `json:"memoryReservedMiB,omitempty"`
	Expect                 GPUOutcome `json:"expect"`
}

// Reading is one metric value with exactly one of Age or ObservedAt.
//
// Age is measured back from Fixture.EvaluatedAt; a negative Age models
// future-dated telemetry. ObservedAt is an absolute timestamp, used for
// clock-skew and zero-timestamp cases.
type Reading struct {
	Value      *Value     `json:"value"`
	Age        *Duration  `json:"age,omitempty"`
	ObservedAt *time.Time `json:"observedAt,omitempty"`
}

// GPUOutcome is the expected Filter result for one GPU: exactly one of
// Reason (rejected) or Score (eligible).
type GPUOutcome struct {
	Reason string   `json:"reason,omitempty"`
	Score  *float64 `json:"score,omitempty"`
}

// Outcome is the expected Select result. When Found is false the
// selection fields must keep their zero values.
type Outcome struct {
	Found        bool    `json:"found"`
	SelectedNode string  `json:"selectedNode,omitempty"`
	SelectedGPU  string  `json:"selectedGPU,omitempty"`
	Score        float64 `json:"score,omitempty"`
}

// Value is a metric value. Besides JSON numbers it accepts the strings
// "NaN", "+Inf", "Inf" and "-Inf", which JSON numbers cannot express.
type Value float64

// UnmarshalJSON implements json.Unmarshaler.
func (v *Value) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		switch s {
		case "NaN":
			*v = Value(math.NaN())
		case "+Inf", "Inf":
			*v = Value(math.Inf(1))
		case "-Inf":
			*v = Value(math.Inf(-1))
		default:
			return fmt.Errorf("invalid metric value %q", s)
		}
		return nil
	}

	var f float64
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	*v = Value(f)
	return nil
}

// Duration is a time.Duration encoded as a Go duration string ("15s").
type Duration time.Duration

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("duration must be a string such as \"15s\": %w", err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// Load reads and validates a fixture file.
func Load(path string) (Fixture, error) {
	f, err := os.Open(path)
	if err != nil {
		return Fixture{}, fmt.Errorf("failed to open fixture: %w", err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxFixtureBytes+1))
	if err != nil {
		return Fixture{}, fmt.Errorf("failed to read fixture: %w", err)
	}
	if len(data) > maxFixtureBytes {
		return Fixture{}, fmt.Errorf("fixture exceeds %d bytes", maxFixtureBytes)
	}

	fixture, err := Parse(data)
	if err != nil {
		return Fixture{}, fmt.Errorf("%s: %w", path, err)
	}
	return fixture, nil
}

// Parse decodes and validates one fixture. Unknown fields and trailing
// data are rejected so that typos cannot silently change a scenario.
func Parse(data []byte) (Fixture, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var f Fixture
	if err := dec.Decode(&f); err != nil {
		return Fixture{}, fmt.Errorf("invalid fixture JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Fixture{}, fmt.Errorf("invalid fixture JSON: trailing data")
	}

	if err := f.Validate(); err != nil {
		return Fixture{}, err
	}
	return f, nil
}

// Validate checks that the fixture is well formed and internally
// consistent. It does not run the scheduler: whether the expectations
// match the engine is checked by tests.
//
// Telemetry values are deliberately not validated, because fixtures
// exist to model invalid, missing and conflicting data.
func (f Fixture) Validate() error {
	if f.Name == "" {
		return fmt.Errorf("fixture name is required")
	}
	if f.EvaluatedAt.IsZero() {
		return fmt.Errorf("evaluatedAt is required")
	}
	if err := f.SchedulingRequest().Validate(); err != nil {
		return fmt.Errorf("request: %w", err)
	}

	type gpuKey struct{ node, gpu string }
	var (
		eligible  bool
		bestScore = math.Inf(-1)
		scores    = map[gpuKey]float64{}
	)

	for i, n := range f.Nodes {
		for j, g := range n.GPUs {
			path := fmt.Sprintf("nodes[%d].gpus[%d]", i, j)
			if err := g.validate(path); err != nil {
				return err
			}
			if g.Expect.Score != nil {
				eligible = true
				bestScore = math.Max(bestScore, *g.Expect.Score)
				scores[gpuKey{n.Name, g.UUID}] = *g.Expect.Score
			}
		}
	}

	minScore := math.Round((bestScore-f.Request.ScoreTolerance)*1e6) / 1e6
	return f.Expect.validate(eligible, minScore, func(node, gpu string) (float64, bool) {
		s, ok := scores[gpuKey{node, gpu}]
		return s, ok
	})
}

func (g GPU) validate(path string) error {
	for _, m := range []struct {
		name    string
		reading *Reading
	}{
		{"temperatureCelsius", g.TemperatureCelsius},
		{"peakTemperatureCelsius", g.PeakTemperatureCelsius},
		{"utilizationPercent", g.UtilizationPercent},
		{"memoryUsedMiB", g.MemoryUsedMiB},
		{"memoryFreeMiB", g.MemoryFreeMiB},
		{"memoryReservedMiB", g.MemoryReservedMiB},
	} {
		if m.reading == nil {
			continue
		}
		if m.reading.Value == nil {
			return fmt.Errorf("%s.%s: value is required", path, m.name)
		}
		if (m.reading.Age == nil) == (m.reading.ObservedAt == nil) {
			return fmt.Errorf(
				"%s.%s: exactly one of age or observedAt is required",
				path,
				m.name,
			)
		}
	}

	e := g.Expect
	switch {
	case (e.Reason == "") == (e.Score == nil):
		return fmt.Errorf("%s.expect: exactly one of reason or score is required", path)
	case e.Reason != "" && !slices.Contains(knownReasons, e.Reason):
		return fmt.Errorf("%s.expect: unknown reason %q", path, e.Reason)
	case e.Score != nil && !(*e.Score >= 0 && *e.Score <= 100):
		return fmt.Errorf("%s.expect: score must be within [0, 100], got %v", path, *e.Score)
	}
	return nil
}

// validate checks the expected decision. minScore is the lowest score
// the selected GPU may have: the best expected score minus the request
// tolerance. Which GPU of the top group wins depends on the tie-break
// hash, so it is checked against the engine by tests, not here.
func (o Outcome) validate(
	eligible bool,
	minScore float64,
	lookup func(node, gpu string) (float64, bool),
) error {
	if !o.Found {
		if o.SelectedNode != "" || o.SelectedGPU != "" || o.Score != 0 {
			return fmt.Errorf("expect: selection must be empty when found is false")
		}
		if eligible {
			return fmt.Errorf("expect: found is false but a GPU is expected to be eligible")
		}
		return nil
	}

	score, ok := lookup(o.SelectedNode, o.SelectedGPU)
	if !ok {
		return fmt.Errorf(
			"expect: selected GPU %s/%s is not expected to be eligible",
			o.SelectedNode,
			o.SelectedGPU,
		)
	}
	if score != o.Score {
		return fmt.Errorf(
			"expect: score %v does not match the selected GPU score %v",
			o.Score,
			score,
		)
	}
	if score < minScore {
		return fmt.Errorf(
			"expect: selected score %v is below the lowest top-group score %v",
			score,
			minScore,
		)
	}
	return nil
}

// RequestFrom converts a scheduling request into its report form.
// A zero CurrentPlacement becomes nil.
func RequestFrom(req scheduling.Request) Request {
	r := Request{
		MaxTemperatureCelsius: req.MaxTemperatureCelsius,
		MaxUtilizationPercent: req.MaxUtilizationPercent,
		MaxTelemetryAge:       Duration(req.MaxTelemetryAge),
		TieBreakKey:           req.TieBreakKey,
		ScoreTolerance:        req.ScoreTolerance,
		MemoryRequestMiB:      req.MemoryRequestMiB,
	}
	if p := req.CurrentPlacement; !p.IsZero() {
		r.CurrentPlacement = &Placement{NodeName: p.NodeName, GPUUUID: p.GPUUUID}
	}
	return r
}

// SchedulingRequest converts the fixture request.
func (f Fixture) SchedulingRequest() scheduling.Request {
	req := scheduling.Request{
		MaxTemperatureCelsius: f.Request.MaxTemperatureCelsius,
		MaxUtilizationPercent: f.Request.MaxUtilizationPercent,
		MaxTelemetryAge:       time.Duration(f.Request.MaxTelemetryAge),
		TieBreakKey:           f.Request.TieBreakKey,
		ScoreTolerance:        f.Request.ScoreTolerance,
		MemoryRequestMiB:      f.Request.MemoryRequestMiB,
	}
	if p := f.Request.CurrentPlacement; p != nil {
		req.CurrentPlacement = scheduling.Placement{NodeName: p.NodeName, GPUUUID: p.GPUUUID}
	}
	return req
}

// Candidates converts the fixture into scheduling candidates in file
// order. Each call returns new readings, so callers may modify them.
// The fixture must have passed Validate (Load and Parse ensure this).
func (f Fixture) Candidates() []scheduling.Candidate {
	var out []scheduling.Candidate
	for _, n := range f.Nodes {
		for _, g := range n.GPUs {
			out = append(out, scheduling.Candidate{Sample: telemetry.Sample{
				NodeName:               n.Name,
				GPUUUID:                g.UUID,
				TemperatureCelsius:     f.reading(g.TemperatureCelsius),
				PeakTemperatureCelsius: f.reading(g.PeakTemperatureCelsius),
				UtilizationPercent:     f.reading(g.UtilizationPercent),
				MemoryUsedMiB:          f.reading(g.MemoryUsedMiB),
				MemoryFreeMiB:          f.reading(g.MemoryFreeMiB),
				MemoryReservedMiB:      f.reading(g.MemoryReservedMiB),
			}})
		}
	}
	return out
}

func (f Fixture) reading(r *Reading) *telemetry.Reading {
	if r == nil {
		return nil
	}
	var at time.Time
	if r.ObservedAt != nil {
		at = *r.ObservedAt
	} else {
		at = f.EvaluatedAt.Add(-time.Duration(*r.Age))
	}
	return &telemetry.Reading{Value: float64(*r.Value), ObservedAt: at}
}
