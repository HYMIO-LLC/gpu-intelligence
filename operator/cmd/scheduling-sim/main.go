// Command scheduling-sim runs the GPU scheduling engine on simulation
// fixtures and explains each decision.
//
// It reads local fixture files only. It does not contact Kubernetes or
// Prometheus, and it does not reserve GPUs or bind Pods.
//
//	go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
//	go run ./cmd/scheduling-sim -format json <fixture.json>
//	go run ./cmd/scheduling-sim -format log <fixture.json>...
//
// The log format prints one structured JSON line per decision, the
// shape a controller would log. The time field is omitted so the
// output is reproducible.
//
// Exit codes: 0 when every fixture meets its expectations, 1 when at
// least one does not, 2 on usage, load or engine errors.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/simulation"
)

const (
	exitPass  = 0
	exitFail  = 1
	exitError = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scheduling-sim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	format := fs.String("format", "text", "output format: text, json or log")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: scheduling-sim [-format text|json|log] fixture.json...")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitPass
		}
		return exitError
	}
	if *format != "text" && *format != "json" && *format != "log" {
		_, _ = fmt.Fprintf(stderr, "unknown format %q\n", *format)
		fs.Usage()
		return exitError
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return exitError
	}

	write := simulation.WriteText
	switch *format {
	case "json":
		write = simulation.WriteJSON
	case "log":
		write = writeLog
	}

	engine := scheduling.NewEngine()
	code := exitPass
	for i, path := range fs.Args() {
		f, err := simulation.Load(path)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return exitError
		}
		report, err := simulation.Run(f, engine)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", path, err)
			return exitError
		}

		if i > 0 && *format == "text" {
			_, _ = fmt.Fprintln(stdout)
		}
		if err := write(stdout, report); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return exitError
		}
		if !report.Expectation.Passed {
			code = exitFail
		}
	}
	return code
}

// writeLog prints one structured decision log line without a time
// field, plus whether the fixture met its expectations.
func writeLog(w io.Writer, r simulation.Report) error {
	logger := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	logger.Info(
		explain.DecisionLogMessage,
		append(r.LogValues(), "expectationPassed", r.Expectation.Passed)...,
	)
	return nil
}
