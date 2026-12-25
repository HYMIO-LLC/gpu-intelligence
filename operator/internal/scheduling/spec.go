package scheduling

import (
	"fmt"
	"time"
)

// Defaults applied by PlacementSpec.Request to unset limits. They match
// the decision command's flag defaults.
const (
	DefaultMaxTemperatureCelsius = 80
	DefaultMaxUtilizationPercent = 90
	DefaultMaxTelemetryAge       = 2 * time.Minute
)

// PlacementSpec is the external form of a request: what a caller
// outside this module states, for example in a custom resource. It
// follows the Week 10 Day 3 request contract.
//
// Unlike Request, the memory need must be stated: nil
// MemoryRequestMiB is an input error, and 0 is an explicit "no memory
// requirement". Memory is in whole MiB, so no rounding rule is needed.
// Tolerations are not part of it yet: the snapshot does not evaluate
// taints.
type PlacementSpec struct {
	// MemoryRequestMiB is required; 0 means no memory requirement.
	MemoryRequestMiB *int64

	// Nil limits take DefaultMaxTemperatureCelsius and
	// DefaultMaxUtilizationPercent.
	MaxTemperatureCelsius *float64
	MaxUtilizationPercent *float64

	// MaxTelemetryAge zero takes DefaultMaxTelemetryAge.
	MaxTelemetryAge time.Duration

	ScoreTolerance float64

	// TieBreakKey empty takes the fallback key passed to Request.
	TieBreakKey string

	CurrentPlacement Placement
}

// Request converts the spec into an engine request and validates it.
//
// fallbackKey is the tie-break key used when the spec has none, for
// example the UID of the object that carries the spec, so that every
// request has a key and a score tolerance is always allowed. An empty
// TieBreakKey and fallbackKey leave the key empty.
//
// Every error wraps ErrInvalidRequest. A request with
// MemoryRequestMiB 0 is the engine's "not asked", which has the same
// effect as stating no memory requirement: free memory is not checked.
func (s PlacementSpec) Request(fallbackKey string) (Request, error) {
	if s.MemoryRequestMiB == nil {
		return Request{}, fmt.Errorf(
			"%w: MemoryRequestMiB is required; state 0 for no memory requirement",
			ErrInvalidRequest,
		)
	}

	req := Request{
		MaxTemperatureCelsius: DefaultMaxTemperatureCelsius,
		MaxUtilizationPercent: DefaultMaxUtilizationPercent,
		MaxTelemetryAge:       DefaultMaxTelemetryAge,
		TieBreakKey:           s.TieBreakKey,
		ScoreTolerance:        s.ScoreTolerance,
		MemoryRequestMiB:      float64(*s.MemoryRequestMiB),
		CurrentPlacement:      s.CurrentPlacement,
	}
	if s.MaxTemperatureCelsius != nil {
		req.MaxTemperatureCelsius = *s.MaxTemperatureCelsius
	}
	if s.MaxUtilizationPercent != nil {
		req.MaxUtilizationPercent = *s.MaxUtilizationPercent
	}
	if s.MaxTelemetryAge != 0 {
		req.MaxTelemetryAge = s.MaxTelemetryAge
	}
	if req.TieBreakKey == "" {
		req.TieBreakKey = fallbackKey
	}

	if err := req.Validate(); err != nil {
		return Request{}, err
	}
	return req, nil
}
