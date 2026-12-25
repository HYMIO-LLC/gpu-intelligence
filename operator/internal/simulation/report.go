package simulation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

// MarshalJSON implements json.Marshaler using a Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// WriteJSON writes the report as indented JSON.
func WriteJSON(w io.Writer, r Report) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode report: %w", err)
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// WriteText writes a human-readable report. The output depends only on
// the report, so it is stable enough for golden files.
func WriteText(w io.Writer, r Report) error {
	return writeText(w, r, true)
}

// WriteDecisionText writes the report like WriteText but without the
// fixture name and the expectations, for decisions that do not come
// from a fixture.
func WriteDecisionText(w io.Writer, r Report) error {
	return writeText(w, r, false)
}

func writeText(w io.Writer, r Report, fixture bool) error {
	var b bytes.Buffer

	if fixture {
		fmt.Fprintf(&b, "Fixture:   %s\n", r.Fixture)
	}
	fmt.Fprintf(&b, "Evaluated: %s\n", r.EvaluatedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "Request:   max %g °C, max %g %%, max age %v",
		r.Request.MaxTemperatureCelsius,
		r.Request.MaxUtilizationPercent,
		time.Duration(r.Request.MaxTelemetryAge))
	if r.Request.TieBreakKey != "" {
		fmt.Fprintf(&b, ", tie-break key %q", r.Request.TieBreakKey)
	}
	if r.Request.ScoreTolerance > 0 {
		fmt.Fprintf(&b, ", score tolerance %g", r.Request.ScoreTolerance)
	}
	memory := r.Request.MemoryRequestMiB > 0
	if memory {
		fmt.Fprintf(&b, ", memory %g MiB", r.Request.MemoryRequestMiB)
	}
	if p := r.Request.CurrentPlacement; p != nil {
		fmt.Fprintf(&b, ", current %s/%s", display(p.NodeName), display(p.GPUUUID))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "\n%s\n", r.Summary)
	if r.NoSelectionCause != "" {
		fmt.Fprintf(&b, "No-selection cause: %s\n", r.NoSelectionCause)
	}

	fmt.Fprintf(&b, "\nEligible (%d):\n", len(r.Ranking))
	if len(r.Ranking) > 0 {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		// Write errors on tw surface from Flush below.
		header := "  RANK\tNODE\tGPU\tSCORE\tTEMP °C\tUTIL %\t"
		if memory {
			header += "FREE MiB\t"
		}
		_, _ = fmt.Fprintln(tw, header+"NOTE")
		for _, g := range r.Ranking {
			note := rankNote(g)
			_, _ = fmt.Fprintf(tw, "  %d\t%s\t%s\t%.3f\t%g\t%g\t",
				g.Rank, display(g.NodeName), display(g.GPUUUID),
				g.Score, g.TemperatureCelsius, g.UtilizationPercent)
			if memory && g.MemoryFreeMiB != nil {
				_, _ = fmt.Fprintf(tw, "%g\t", *g.MemoryFreeMiB)
			}
			_, _ = fmt.Fprintln(tw, note)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	fmt.Fprintf(&b, "\nRejected (%d):\n", len(r.Rejected))
	if len(r.Rejected) > 0 {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "  NODE\tGPU\tREASON\tDETAIL")
		for _, g := range r.Rejected {
			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n",
				display(g.NodeName), display(g.GPUUUID), g.Reason, g.Detail)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	if fixture {
		writeExpectation(&b, r.Expectation)
	}

	_, err := w.Write(trimTrailingSpace(b.Bytes()))
	return err
}

// rankNote is the NOTE column of a ranking row.
func rankNote(g RankedGPU) string {
	switch {
	case g.Rank == 1 && g.Current:
		return "selected, current placement"
	case g.Rank == 1:
		return "selected"
	case g.Current:
		return "current placement, outside the top group"
	case g.TopGroup:
		return "top group, not chosen"
	}
	return ""
}

func writeExpectation(b *bytes.Buffer, e Expectation) {
	if e.Passed {
		fmt.Fprintf(b, "\nExpectations: PASS\n")
		return
	}
	fmt.Fprintf(b, "\nExpectations: FAIL (%d)\n", len(e.Mismatches))
	for _, m := range e.Mismatches {
		fmt.Fprintf(b, "  - %s\n", m)
	}
}

// trimTrailingSpace removes the padding tabwriter leaves after an
// empty last column.
func trimTrailingSpace(data []byte) []byte {
	lines := bytes.Split(data, []byte("\n"))
	for i, line := range lines {
		lines[i] = bytes.TrimRight(line, " ")
	}
	return bytes.Join(lines, []byte("\n"))
}

// display makes empty identities visible in tables.
func display(s string) string {
	if s == "" {
		return `""`
	}
	return s
}
