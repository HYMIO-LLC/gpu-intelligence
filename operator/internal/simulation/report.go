package simulation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
)

// WriteJSON writes the report as indented JSON.
func WriteJSON(w io.Writer, r Report) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode report: %w", err)
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// WriteText writes a human-readable report: the fixture name, the
// decision as explain.WriteText writes it, and the expectations. The
// output depends only on the report, so it is stable enough for golden
// files.
func WriteText(w io.Writer, r Report) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Fixture:   %s\n", r.Fixture)
	if err := explain.WriteText(&b, r.Report); err != nil {
		return err
	}
	writeExpectation(&b, r.Expectation)
	_, err := w.Write(b.Bytes())
	return err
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
