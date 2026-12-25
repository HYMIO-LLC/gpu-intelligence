package explain

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// Request is scheduling.Request in report form, with a JSON duration
// string. Fixtures use the same form.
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

// MarshalJSON implements json.Marshaler using a Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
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

// Scheduling converts the request back into its engine form.
func (r Request) Scheduling() scheduling.Request {
	req := scheduling.Request{
		MaxTemperatureCelsius: r.MaxTemperatureCelsius,
		MaxUtilizationPercent: r.MaxUtilizationPercent,
		MaxTelemetryAge:       time.Duration(r.MaxTelemetryAge),
		TieBreakKey:           r.TieBreakKey,
		ScoreTolerance:        r.ScoreTolerance,
		MemoryRequestMiB:      r.MemoryRequestMiB,
	}
	if p := r.CurrentPlacement; p != nil {
		req.CurrentPlacement = scheduling.Placement{NodeName: p.NodeName, GPUUUID: p.GPUUUID}
	}
	return req
}
