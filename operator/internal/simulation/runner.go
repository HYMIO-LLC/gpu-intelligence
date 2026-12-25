package simulation

import (
	"fmt"
	"slices"
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// Report explains one scheduling decision on a fixture: the
// explanation of package explain plus the fixture name and the
// comparison with the fixture's expectations.
type Report struct {
	Fixture string `json:"fixture"`
	explain.Report
	Expectation Expectation `json:"expectation"`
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

// Explain is explain.Explain with a report name, for candidates that
// do not come from a fixture file. The report has no expectations:
// Expectation keeps its zero value, so callers must not read
// Expectation.Passed.
func Explain(
	name string,
	candidates []scheduling.Candidate,
	req scheduling.Request,
	now time.Time,
	engine scheduling.Engine,
) (Report, error) {
	r, err := explain.Explain(candidates, req, now, engine)
	if err != nil {
		return Report{}, err
	}
	return Report{Fixture: name, Report: r}, nil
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
