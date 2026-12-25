package simulation

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// Report explains one scheduling decision on a fixture.
//
// Ranking and Rejected together list every candidate exactly once.
// Reasons come from scheduling.Filter; Detail strings only describe
// the values behind a reason and never decide it.
type Report struct {
	Fixture     string         `json:"fixture"`
	EvaluatedAt time.Time      `json:"evaluatedAt"`
	Request     Request        `json:"request"`
	Candidates  int            `json:"candidates"`
	Found       bool           `json:"found"`
	Selected    *RankedGPU     `json:"selected,omitempty"`
	Summary     string         `json:"summary"`
	Ranking     []RankedGPU    `json:"ranking"`
	Rejected    []RejectedGPU  `json:"rejected"`
	Reasons     map[string]int `json:"reasons"`
	// NoSelectionCause is set only when Found is false.
	NoSelectionCause string      `json:"noSelectionCause,omitempty"`
	Expectation      Expectation `json:"expectation"`
}

// No-selection causes. They separate "no data to trust" from "every
// GPU is busy or hot", which need different operator responses.
const (
	// CauseNoCandidates means there were no samples at all.
	CauseNoCandidates = "NoCandidates"
	// CauseTelemetryUnavailable means every rejection is a data problem:
	// identity, duplicate, a GPU UUID on several Nodes, missing,
	// invalid, future or stale telemetry, or unknown memory capacity.
	// The live decision command also uses it when there are no
	// candidates because a Node's telemetry fetch failed; Explain alone
	// cannot see fetches and reports NoCandidates then.
	CauseTelemetryUnavailable = "TelemetryUnavailable"
	// CauseLimitsExceeded means every candidate had trustworthy data but
	// exceeded the temperature or utilization limit or had less free
	// memory than requested.
	CauseLimitsExceeded = "LimitsExceeded"
	// CauseMixed means both kinds of rejection occurred.
	CauseMixed = "Mixed"
)

// RankedGPU is an eligible GPU. Rank 1 is the engine's selection.
// TopGroup means the score is within the request's ScoreTolerance of
// the best score (equal to it when the tolerance is 0), so the order
// inside the group comes from the tie-break, not from the score.
//
// MemoryFreeMiB is set only when the request states a memory need; it
// is the reading that admitted the GPU and never affects the rank.
// PeakTemperatureCelsius is set only for a smoothed sample; it passed
// the temperature limit and never affects the rank either. Current
// marks the request's current placement; it ranks first only inside
// the top group.
type RankedGPU struct {
	Rank                   int      `json:"rank"`
	NodeName               string   `json:"nodeName"`
	GPUUUID                string   `json:"gpuUUID"`
	Score                  float64  `json:"score"`
	TemperatureCelsius     float64  `json:"temperatureCelsius"`
	PeakTemperatureCelsius *float64 `json:"peakTemperatureCelsius,omitempty"`
	UtilizationPercent     float64  `json:"utilizationPercent"`
	MemoryFreeMiB          *float64 `json:"memoryFreeMiB,omitempty"`
	TopGroup               bool     `json:"topGroup,omitempty"`
	// Current marks the request's current placement.
	Current bool `json:"current,omitempty"`
}

// RejectedGPU is a candidate removed by Filter.
type RejectedGPU struct {
	NodeName string `json:"nodeName"`
	GPUUUID  string `json:"gpuUUID"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail"`
}

// Expectation compares the report with the fixture's expect fields.
type Expectation struct {
	Passed     bool     `json:"passed"`
	Mismatches []string `json:"mismatches,omitempty"`
}

// Run evaluates the fixture with engine and explains the decision.
//
// The ranking is the engine's own (Decision.Ranking). If the Decision
// is not self-consistent, Run returns an error rather than an
// explanation that does not match the real result.
func Run(f Fixture, engine scheduling.Engine) (Report, error) {
	r, err := Explain(f.Name, f.Candidates(), f.SchedulingRequest(), f.EvaluatedAt, engine)
	if err != nil {
		return Report{}, err
	}
	r.Expectation = f.check(r)
	return r, nil
}

// Explain evaluates candidates with engine at now and explains the
// decision, the same way Run does for a fixture. name labels the
// report and may be empty, for example for a live snapshot.
//
// The report has no expectations: Expectation keeps its zero value,
// so callers outside fixtures must not read Expectation.Passed.
func Explain(
	name string,
	candidates []scheduling.Candidate,
	req scheduling.Request,
	now time.Time,
	engine scheduling.Engine,
) (Report, error) {
	// The details below assume a valid request, even if engine does not
	// check it.
	if err := req.Validate(); err != nil {
		return Report{}, err
	}
	decision, err := engine.Select(candidates, req, now)
	if err != nil {
		return Report{}, fmt.Errorf("select failed: %w", err)
	}

	r := Report{
		Fixture:     name,
		EvaluatedAt: now,
		Request:     RequestFrom(req),
		Candidates:  len(candidates),
		Found:       decision.Found,
		Ranking:     rankGPUs(decision.Ranking, req),
		Rejected:    explainRejections(decision.Rejections, candidates, req, now),
		Reasons:     map[string]int{},
	}
	for _, rej := range r.Rejected {
		r.Reasons[rej.Reason]++
	}

	if err := checkConsistent(decision, len(candidates), r.Ranking); err != nil {
		return Report{}, err
	}
	if r.Found {
		r.Selected = &r.Ranking[0]
	} else {
		r.NoSelectionCause = noSelectionCause(r.Candidates, r.Reasons)
	}
	r.Summary = summarize(r)
	return r, nil
}

// rankGPUs converts the engine's ranking into report rows.
func rankGPUs(ranked []scheduling.Ranked, req scheduling.Request) []RankedGPU {
	ranking := make([]RankedGPU, 0, len(ranked))
	for i, r := range ranked {
		s := r.Candidate.Sample
		row := RankedGPU{
			Rank:               i + 1,
			NodeName:           s.NodeName,
			GPUUUID:            s.GPUUUID,
			Score:              r.Score,
			TemperatureCelsius: s.TemperatureCelsius.Value,
			UtilizationPercent: s.UtilizationPercent.Value,
			TopGroup:           r.TopGroup,
			Current:            r.Current,
		}
		if s.PeakTemperatureCelsius != nil {
			peak := s.PeakTemperatureCelsius.Value
			row.PeakTemperatureCelsius = &peak
		}
		// Filter guarantees a free reading when memory was requested.
		if req.MemoryRequestMiB > 0 {
			free := s.MemoryFreeMiB.Value
			row.MemoryFreeMiB = &free
		}
		ranking = append(ranking, row)
	}
	return ranking
}

// topGroupSize counts the leading TopGroup entries.
func topGroupSize(ranking []RankedGPU) int {
	n := 0
	for _, g := range ranking {
		if !g.TopGroup {
			break
		}
		n++
	}
	return n
}

// checkConsistent rejects a Decision that contradicts itself: Found
// without a ranking, a winner that is not the first ranked GPU, or
// candidates that are neither ranked nor rejected. Whether the ranking
// is Rank over Filter is the engine's contract, tested in scheduling.
func checkConsistent(
	d scheduling.Decision,
	candidates int,
	ranking []RankedGPU,
) error {
	if d.Found != (len(ranking) > 0) {
		return fmt.Errorf(
			"engine decision disagrees with ranking: Found=%v with %d eligible GPUs",
			d.Found,
			len(ranking),
		)
	}
	if d.Found {
		top := ranking[0]
		if d.SelectedNode != top.NodeName || d.SelectedGPU != top.GPUUUID || d.Score != top.Score {
			return fmt.Errorf(
				"engine decision disagrees with ranking: selected %s/%s (%v), ranking starts with %s/%s (%v)",
				d.SelectedNode, d.SelectedGPU, d.Score,
				top.NodeName, top.GPUUUID, top.Score,
			)
		}
	}
	if n := len(ranking) + len(d.Rejections); n != candidates {
		return fmt.Errorf(
			"engine decision covers %d of %d candidates (%d ranked, %d rejected)",
			n, candidates, len(ranking), len(d.Rejections),
		)
	}
	return nil
}

func summarize(r Report) string {
	if !r.Found {
		if r.Candidates == 0 {
			return "No eligible GPU: there are no candidates."
		}
		return fmt.Sprintf(
			"No eligible GPU: all %d candidates rejected (%s).",
			r.Candidates,
			formatReasons(r.Reasons),
		)
	}

	sel := r.Ranking[0]
	var b strings.Builder
	fmt.Fprintf(&b, "Selected %s/%s with score %.3f; %d of %d candidates eligible, %d rejected.",
		sel.NodeName, sel.GPUUUID, sel.Score, len(r.Ranking), r.Candidates, len(r.Rejected))

	tieBreak := "NodeName, then GPUUUID"
	if r.Request.TieBreakKey != "" {
		tieBreak = "tie-break key hash, then NodeName, GPUUUID"
	}
	group := topGroupSize(r.Ranking)

	switch {
	case len(r.Ranking) == 1:
		b.WriteString(" It was the only eligible GPU.")
	case sel.Current && group > 1:
		fmt.Fprintf(&b, " It is the current placement, kept inside the top group of %d (best score %.3f).",
			group, bestScore(r.Ranking))
		return b.String()
	case group > 1 && r.Request.ScoreTolerance > 0:
		fmt.Fprintf(&b, " %d GPUs within tolerance %g of the best score %.3f; the tie-break (%s) chose it.",
			group, r.Request.ScoreTolerance, bestScore(r.Ranking), tieBreak)
	case group > 1:
		fmt.Fprintf(&b, " %d GPUs tie at %.3f; the tie-break (%s) chose it.",
			group, sel.Score, tieBreak)
	default:
		next := r.Ranking[1]
		fmt.Fprintf(&b, " It leads %s/%s (%.3f) by %.3f.",
			next.NodeName, next.GPUUUID, next.Score, sel.Score-next.Score)
	}
	b.WriteString(currentNote(r))
	return b.String()
}

// currentNote says where the current placement ended up when the
// summary has not explained it yet. It is empty without a placement.
func currentNote(r Report) string {
	p := r.Request.CurrentPlacement
	if p == nil {
		return ""
	}
	for _, g := range r.Ranking {
		if g.Current && g.Rank == 1 {
			return " It is the current placement."
		}
		if g.Current {
			return fmt.Sprintf(" The current placement %s/%s (%.3f) is outside the top group.",
				g.NodeName, g.GPUUUID, g.Score)
		}
	}
	for _, g := range r.Rejected {
		if g.NodeName == p.NodeName && g.GPUUUID == p.GPUUUID {
			return fmt.Sprintf(" The current placement %s/%s is rejected (%s).",
				g.NodeName, g.GPUUUID, g.Reason)
		}
	}
	return fmt.Sprintf(" The current placement %s/%s is not in the snapshot.", p.NodeName, p.GPUUUID)
}

// bestScore returns the highest score in a non-empty ranking.
func bestScore(ranking []RankedGPU) float64 {
	best := ranking[0].Score
	for _, g := range ranking[1:] {
		best = max(best, g.Score)
	}
	return best
}

// noSelectionCause classifies why nothing was selected.
func noSelectionCause(candidates int, reasons map[string]int) string {
	if candidates == 0 {
		return CauseNoCandidates
	}
	var data, limits int
	for reason, n := range reasons {
		switch reason {
		case scheduling.ReasonTemperatureExceeded,
			scheduling.ReasonUtilizationExceeded,
			scheduling.ReasonInsufficientMemory:
			limits += n
		default:
			data += n
		}
	}
	switch {
	case limits == 0:
		return CauseTelemetryUnavailable
	case data == 0:
		return CauseLimitsExceeded
	default:
		return CauseMixed
	}
}

// formatReasons renders reason counts in Filter check order.
func formatReasons(counts map[string]int) string {
	var parts []string
	for _, reason := range knownReasons {
		if n := counts[reason]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", reason, n))
		}
	}
	return strings.Join(parts, ", ")
}

func explainRejections(
	rejections []scheduling.Rejection,
	candidates []scheduling.Candidate,
	req scheduling.Request,
	now time.Time,
) []RejectedGPU {
	type gpuKey struct{ node, gpu string }
	samples := map[gpuKey][]telemetry.Sample{}
	nodes := map[string]map[string]struct{}{}
	for _, c := range candidates {
		k := gpuKey{c.Sample.NodeName, c.Sample.GPUUUID}
		samples[k] = append(samples[k], c.Sample)
		if identityDetail(c.Sample) != "" {
			continue // Filter does not count invalid identities
		}
		if nodes[k.gpu] == nil {
			nodes[k.gpu] = map[string]struct{}{}
		}
		nodes[k.gpu][k.node] = struct{}{}
	}

	out := make([]RejectedGPU, 0, len(rejections))
	for _, rej := range rejections {
		group := samples[gpuKey{rej.NodeName, rej.GPUUUID}]
		detail := rejectionDetail(group[0], rej.Reason, len(group), req, now)
		if rej.Reason == scheduling.ReasonConflictingGPUNode {
			detail = conflictDetail(nodes[rej.GPUUUID], rej.NodeName)
		}
		out = append(out, RejectedGPU{
			NodeName: rej.NodeName,
			GPUUUID:  rej.GPUUUID,
			Reason:   rej.Reason,
			Detail:   detail,
		})
	}
	return out
}

// conflictDetail names the other Nodes that report the same GPU UUID
// with a valid identity, sorted.
func conflictDetail(nodes map[string]struct{}, self string) string {
	var others []string
	for n := range nodes {
		if n != self {
			others = append(others, n)
		}
	}
	slices.Sort(others)
	return "GPU UUID also reported by " + strings.Join(others, ", ")
}

// rejectionDetail describes the values behind a Filter reason.
// copies is the number of samples sharing the GPU identity.
func rejectionDetail(
	s telemetry.Sample,
	reason string,
	copies int,
	req scheduling.Request,
	now time.Time,
) string {
	switch reason {
	case scheduling.ReasonInvalidIdentity:
		return identityDetail(s)

	case scheduling.ReasonDuplicateGPU:
		return fmt.Sprintf("%d samples reported for the same Node and GPU UUID", copies)

	case scheduling.ReasonMissingTelemetry:
		var missing []string
		if s.TemperatureCelsius == nil {
			missing = append(missing, "temperature")
		}
		if s.UtilizationPercent == nil {
			missing = append(missing, "utilization")
		}
		return "no " + strings.Join(missing, " or ") + " reading"

	case scheduling.ReasonInvalidTelemetry:
		if err := s.Validate(); err != nil {
			return err.Error()
		}

	case scheduling.ReasonFutureTelemetry, scheduling.ReasonStaleTelemetry:
		// Same order as Filter: temperature, utilization, peak
		// temperature when present, then free memory when the request
		// states a memory need.
		readings := []struct {
			name    string
			reading *telemetry.Reading
		}{
			{"temperature", s.TemperatureCelsius},
			{"utilization", s.UtilizationPercent},
		}
		if s.PeakTemperatureCelsius != nil {
			readings = append(readings, struct {
				name    string
				reading *telemetry.Reading
			}{"peak temperature", s.PeakTemperatureCelsius})
		}
		if req.MemoryRequestMiB > 0 {
			readings = append(readings, struct {
				name    string
				reading *telemetry.Reading
			}{"free memory", s.MemoryFreeMiB})
		}
		for _, m := range readings {
			age := now.Sub(m.reading.ObservedAt)
			if age < 0 {
				return fmt.Sprintf("%s observed %v in the future", m.name, -age)
			}
			if age > req.MaxTelemetryAge {
				return fmt.Sprintf("%s is %v old, limit %v", m.name, age, req.MaxTelemetryAge)
			}
		}

	case scheduling.ReasonTemperatureExceeded:
		if s.TemperatureCelsius.Value <= req.MaxTemperatureCelsius {
			// Only the peak reading of a smoothed sample is over.
			return fmt.Sprintf("peak temperature %g °C exceeds limit %g °C (average %g °C)",
				s.PeakTemperatureCelsius.Value, req.MaxTemperatureCelsius, s.TemperatureCelsius.Value)
		}
		return fmt.Sprintf("temperature %g °C exceeds limit %g °C",
			s.TemperatureCelsius.Value, req.MaxTemperatureCelsius)

	case scheduling.ReasonUtilizationExceeded:
		return fmt.Sprintf("utilization %g %% exceeds limit %g %%",
			s.UtilizationPercent.Value, req.MaxUtilizationPercent)

	case scheduling.ReasonUnknownMemoryCapacity:
		return fmt.Sprintf("no free memory reading, %g MiB requested", req.MemoryRequestMiB)

	case scheduling.ReasonInsufficientMemory:
		detail := fmt.Sprintf("free memory %g MiB below request %g MiB",
			s.MemoryFreeMiB.Value, req.MemoryRequestMiB)
		// Total is shown only when all three parts are reported; it is
		// an explanation and never decides admission.
		if s.MemoryUsedMiB != nil && s.MemoryReservedMiB != nil {
			detail += fmt.Sprintf(" (total %g MiB)",
				s.MemoryUsedMiB.Value+s.MemoryFreeMiB.Value+s.MemoryReservedMiB.Value)
		}
		return detail
	}
	return ""
}

// identityDetail explains an InvalidIdentity rejection.
func identityDetail(s telemetry.Sample) string {
	var empty, padded []string
	for _, field := range []struct{ name, value string }{
		{"Node name", s.NodeName},
		{"GPU UUID", s.GPUUUID},
	} {
		switch strings.TrimSpace(field.value) {
		case "":
			empty = append(empty, field.name)
		case field.value:
		default:
			padded = append(padded, field.name)
		}
	}
	var parts []string
	if len(empty) > 0 {
		parts = append(parts, "empty "+strings.Join(empty, " and "))
	}
	if len(padded) > 0 {
		parts = append(parts, "leading or trailing whitespace in "+strings.Join(padded, " and "))
	}
	return strings.Join(parts, "; ")
}

// check compares the report with the fixture's expectations.
// Scores are compared at the engine's 1e-6 resolution.
func (f Fixture) check(r Report) Expectation {
	var want, got []string
	for _, n := range f.Nodes {
		for _, g := range n.GPUs {
			want = append(want, outcomeKey(n.Name, g.UUID, g.Expect.Reason, g.Expect.Score))
		}
	}
	for _, g := range r.Ranking {
		got = append(got, outcomeKey(g.NodeName, g.GPUUUID, "", &g.Score))
	}
	for _, g := range r.Rejected {
		got = append(got, outcomeKey(g.NodeName, g.GPUUUID, g.Reason, nil))
	}
	slices.Sort(want)
	slices.Sort(got)

	var e Expectation
	for _, w := range want {
		if i := slices.Index(got, w); i >= 0 {
			got = slices.Delete(got, i, i+1)
			continue
		}
		e.Mismatches = append(e.Mismatches, "expected but not produced: "+w)
	}
	for _, g := range got {
		e.Mismatches = append(e.Mismatches, "produced but not expected: "+g)
	}

	wantDecision := decisionKey(f.Expect.Found, f.Expect.SelectedNode, f.Expect.SelectedGPU, f.Expect.Score)
	gotDecision := decisionKey(false, "", "", 0)
	if r.Selected != nil {
		gotDecision = decisionKey(true, r.Selected.NodeName, r.Selected.GPUUUID, r.Selected.Score)
	}
	if wantDecision != gotDecision {
		e.Mismatches = append(e.Mismatches,
			fmt.Sprintf("decision: got %s, want %s", gotDecision, wantDecision))
	}

	e.Passed = len(e.Mismatches) == 0
	return e
}

func outcomeKey(node, gpu, reason string, score *float64) string {
	if score != nil {
		return fmt.Sprintf("%s/%s eligible score=%.6f", node, gpu, *score)
	}
	return fmt.Sprintf("%s/%s rejected %s", node, gpu, reason)
}

func decisionKey(found bool, node, gpu string, score float64) string {
	if !found {
		return "no selection"
	}
	return fmt.Sprintf("%s/%s score=%.6f", node, gpu, score)
}
