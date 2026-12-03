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
// The set of keys is bounded: it never lists every GPU, so a line stays
// small on large clusters. Per-GPU ranking and rejection details stay in
// the Report. The only memory key is the requested amount
// (memoryRequestMiB, 0 when no memory need was stated); no per-GPU free
// or used memory is logged. The tie-break key itself is not logged,
// only whether one was set.
func (r Report) LogValues() []any {
	kv := []any{
		"fixture", r.Fixture,
		"evaluatedAt", r.EvaluatedAt.UTC().Format(time.RFC3339),
		"found", r.Found,
		"candidates", r.Candidates,
		"eligible", len(r.Ranking),
		"rejected", len(r.Rejected),
		"reasons", r.Reasons,
		"scoreTolerance", r.Request.ScoreTolerance,
		"tieBreakKeySet", r.Request.TieBreakKey != "",
		"memoryRequestMiB", r.Request.MemoryRequestMiB,
	}

	if !r.Found {
		return append(kv, "noSelectionCause", r.NoSelectionCause)
	}

	sel := r.Ranking[0]
	kv = append(kv,
		"selectedNode", sel.NodeName,
		"selectedGPU", sel.GPUUUID,
		"score", sel.Score,
	)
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
