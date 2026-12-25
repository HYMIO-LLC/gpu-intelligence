package simulation

import (
	"math"
	"time"
)

// DecisionLogMessage is the message for one decision log line.
const DecisionLogMessage = "GPU scheduling decision"

// LogValues returns key/value pairs for one structured log line per
// decision, for use with logr (log.Info(DecisionLogMessage,
// r.LogValues()...)) or log/slog.
//
// The fixture key is omitted when the report has no name, as for a
// live snapshot. The set of keys is bounded: it never lists every GPU, so a line stays
// small on large clusters. Per-GPU ranking and rejection details stay in
// the Report. The only memory key is the requested amount
// (memoryRequestMiB, 0 when no memory need was stated); no per-GPU free
// or used memory is logged. The tie-break key itself is not logged,
// only whether one was set. The current placement is not logged
// either: currentKept, present only when a placement was given and a
// GPU was selected, says whether the selection is that placement.
func (r Report) LogValues() []any {
	var kv []any
	if r.Fixture != "" {
		kv = append(kv, "fixture", r.Fixture)
	}
	kv = append(kv,
		"evaluatedAt", r.EvaluatedAt.UTC().Format(time.RFC3339),
		"found", r.Found,
		"candidates", r.Candidates,
		"eligible", len(r.Ranking),
		"rejected", len(r.Rejected),
		"reasons", r.Reasons,
		"scoreTolerance", r.Request.ScoreTolerance,
		"tieBreakKeySet", r.Request.TieBreakKey != "",
		"memoryRequestMiB", r.Request.MemoryRequestMiB,
	)

	if !r.Found {
		return append(kv, "noSelectionCause", r.NoSelectionCause)
	}

	sel := r.Ranking[0]
	kv = append(kv,
		"selectedNode", sel.NodeName,
		"selectedGPU", sel.GPUUUID,
		"score", sel.Score,
	)
	if r.Request.CurrentPlacement != nil {
		kv = append(kv, "currentKept", sel.Current)
	}
	// margin is the selected score minus the runner-up score. With a
	// score tolerance it can be negative.
	if len(r.Ranking) > 1 {
		next := r.Ranking[1]
		kv = append(kv,
			"runnerUpNode", next.NodeName,
			"runnerUpGPU", next.GPUUUID,
			"margin", math.Round((sel.Score-next.Score)*1e6)/1e6,
			"topGroup", topGroupSize(r.Ranking),
		)
	}
	return kv
}
