// Command scheduling-sim runs the GPU scheduling engine on simulation
// fixtures and explains each decision.
//
// It reads local fixture files only. It does not contact Kubernetes or
// Prometheus, and it does not reserve GPUs or bind Pods.
//
//	go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
//	go run ./cmd/scheduling-sim -format json <fixture.json>
//
// Exit codes: 0 when every fixture meets its expectations, 1 when at
// least one does not, 2 on usage, load or engine errors.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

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
	format := fs.String("format", "text", "output format: text or json")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: scheduling-sim [-format text|json] fixture.json...")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitPass
		}
		return exitError
	}
	if *format != "text" && *format != "json" {
		_, _ = fmt.Fprintf(stderr, "unknown format %q\n", *format)
		fs.Usage()
		return exitError
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return exitError
	}

	write := simulation.WriteText
	if *format == "json" {
		write = simulation.WriteJSON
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
