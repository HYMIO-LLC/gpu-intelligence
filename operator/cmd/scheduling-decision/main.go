// Command scheduling-decision recommends one GPU for a single-GPU
// workload from the live cluster and explains the decision.
//
// It lists Nodes from the Kubernetes API, fetches GPU telemetry from
// Prometheus, builds one snapshot and runs the scheduling engine on it.
// It is read-only: the only Kubernetes call is a Node list, and it
// never reserves GPUs, binds Pods or writes any object.
//
//	go run ./cmd/scheduling-decision -prometheus-url http://localhost:9090
//	go run ./cmd/scheduling-decision -format text -memory-request-mib 8192
//	go run ./cmd/scheduling-decision -context kind-hymio-dev -format json
//
// The log format (default) prints one structured JSON line: the
// decision log fields of the simulation runner plus the Node counts
// per snapshot state.
//
// Exit codes: 0 when a GPU is selected, 1 when no GPU is eligible,
// 2 on usage, Kubernetes, snapshot or request errors.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/simulation"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/snapshot"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

const (
	exitSelected   = 0
	exitNoGPU      = 1
	exitError      = 2
	nodeListLimit  = 500
	prometheusEnv  = "PROMETHEUS_URL"
	defaultTimeout = time.Minute
)

// listNodesFunc returns every Node of the cluster.
type listNodesFunc func(ctx context.Context) ([]corev1.Node, error)

// newListerFunc builds a Node lister from the kubeconfig flags.
type newListerFunc func(kubeconfig, kubeContext string) (listNodesFunc, error)

// options are the parsed command-line flags.
type options struct {
	kubeconfig    string
	kubeContext   string
	prometheusURL string
	format        string
	timeout       time.Duration
	request       scheduling.Request
}

func main() {
	os.Exit(run(
		context.Background(),
		os.Args[1:],
		os.Stdout,
		os.Stderr,
		newKubernetesLister,
	))
}

func run(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	newLister newListerFunc,
) int {
	opts, code, ok := parseFlags(args, stderr)
	if !ok {
		return code
	}

	// Reject an invalid request before any API or Prometheus call.
	if err := opts.request.Validate(); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}

	list, err := newLister(opts.kubeconfig, opts.kubeContext)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Kubernetes client: %v\n", err)
		return exitError
	}

	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	nodes, err := list(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "failed to list Nodes: %v\n", err)
		return exitError
	}

	snap, err := snapshot.NewBuilder(telemetry.NewPrometheusClient(opts.prometheusURL)).Build(ctx, nodes)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "failed to build snapshot: %v\n", err)
		return exitError
	}

	report, err := simulation.Explain("", snap.Candidates, opts.request, snap.TakenAt, scheduling.NewEngine())
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}

	write := map[string]func(io.Writer, snapshot.Snapshot, simulation.Report) error{
		"log":  writeLog,
		"json": writeJSON,
		"text": writeText,
	}[opts.format]
	if err := write(stdout, snap, report); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}

	if !report.Found {
		return exitNoGPU
	}
	return exitSelected
}

// parseFlags returns the options, or the exit code and false when the
// command must stop.
func parseFlags(args []string, stderr io.Writer) (options, int, bool) {
	var opts options
	fs := flag.NewFlagSet("scheduling-decision", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fs.StringVar(&opts.kubeconfig, "kubeconfig", "",
		"path to a kubeconfig; empty uses KUBECONFIG, ~/.kube/config or in-cluster")
	fs.StringVar(&opts.kubeContext, "context", "", "kubeconfig context; empty uses the current context")
	fs.StringVar(&opts.prometheusURL, "prometheus-url", os.Getenv(prometheusEnv),
		"Prometheus base URL (default from "+prometheusEnv+")")
	fs.StringVar(&opts.format, "format", "log", "output format: log, json or text")
	fs.DurationVar(&opts.timeout, "timeout", defaultTimeout, "budget for the Node list and every telemetry fetch")

	req := &opts.request
	fs.Float64Var(&req.MaxTemperatureCelsius, "max-temperature-celsius", 80, "highest eligible GPU temperature")
	fs.Float64Var(&req.MaxUtilizationPercent, "max-utilization-percent", 90, "highest eligible GPU utilization")
	fs.DurationVar(&req.MaxTelemetryAge, "max-telemetry-age", 2*time.Minute, "oldest usable reading")
	fs.Float64Var(&req.MemoryRequestMiB, "memory-request-mib", 0,
		"GPU memory the workload needs; 0 skips the memory check")
	fs.StringVar(&req.TieBreakKey, "tie-break-key", "", "workload identity for the tie-break, for example a Pod UID")
	fs.Float64Var(&req.ScoreTolerance, "score-tolerance", 0,
		"score points within the best that compete; needs -tie-break-key")

	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: scheduling-decision -prometheus-url URL [flags]")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, exitSelected, false
		}
		return opts, exitError, false
	}

	var problem string
	switch {
	case fs.NArg() > 0:
		problem = fmt.Sprintf("unexpected arguments: %v", fs.Args())
	case opts.prometheusURL == "":
		problem = "-prometheus-url or " + prometheusEnv + " is required"
	case !slices.Contains([]string{"log", "json", "text"}, opts.format):
		problem = fmt.Sprintf("unknown format %q", opts.format)
	case opts.timeout <= 0:
		problem = "-timeout must be positive"
	}
	if problem != "" {
		_, _ = fmt.Fprintln(stderr, problem)
		fs.Usage()
		return opts, exitError, false
	}
	return opts, 0, true
}

// newKubernetesLister builds a lister from a kubeconfig, the same way
// kubectl resolves it.
func newKubernetesLister(kubeconfig, kubeContext string) (listNodesFunc, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		rules,
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext},
	).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load kubeconfig: %w", err)
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}
	return func(ctx context.Context) ([]corev1.Node, error) {
		return listNodes(ctx, clientset)
	}, nil
}

// listNodes lists every Node page by page. It is the only Kubernetes
// call of the command.
func listNodes(
	ctx context.Context,
	clientset kubernetes.Interface,
) ([]corev1.Node, error) {
	var nodes []corev1.Node
	opts := metav1.ListOptions{Limit: nodeListLimit}
	for {
		page, err := clientset.CoreV1().Nodes().List(ctx, opts)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, page.Items...)
		if page.Continue == "" {
			return nodes, nil
		}
		opts.Continue = page.Continue
	}
}

// logValues are the decision log fields plus the snapshot Node counts.
// The keys stay bounded: one count per Node state, never one per Node.
func logValues(snap snapshot.Snapshot, r simulation.Report) []any {
	states := map[string]int{}
	for state, n := range snap.StateCounts() {
		states[string(state)] = n
	}
	return append(r.LogValues(),
		"nodes", len(snap.Nodes),
		"nodeStates", states,
	)
}

func writeLog(w io.Writer, snap snapshot.Snapshot, r simulation.Report) error {
	logger := slog.New(slog.NewJSONHandler(w, nil))
	logger.Info(simulation.DecisionLogMessage, logValues(snap, r)...)
	return nil
}

// output is the JSON document: the snapshot Nodes and the explained
// decision. Fixture expectations do not apply to a live decision and
// are left out.
type output struct {
	TakenAt          time.Time                `json:"takenAt"`
	Request          simulation.Request       `json:"request"`
	Nodes            []snapshot.NodeStatus    `json:"nodes"`
	Candidates       int                      `json:"candidates"`
	Found            bool                     `json:"found"`
	Selected         *simulation.RankedGPU    `json:"selected,omitempty"`
	Summary          string                   `json:"summary"`
	NoSelectionCause string                   `json:"noSelectionCause,omitempty"`
	Ranking          []simulation.RankedGPU   `json:"ranking"`
	Rejected         []simulation.RejectedGPU `json:"rejected"`
	Reasons          map[string]int           `json:"reasons"`
}

func writeJSON(w io.Writer, snap snapshot.Snapshot, r simulation.Report) error {
	data, err := json.MarshalIndent(output{
		TakenAt:          snap.TakenAt,
		Request:          r.Request,
		Nodes:            snap.Nodes,
		Candidates:       r.Candidates,
		Found:            r.Found,
		Selected:         r.Selected,
		Summary:          r.Summary,
		NoSelectionCause: r.NoSelectionCause,
		Ranking:          r.Ranking,
		Rejected:         r.Rejected,
		Reasons:          r.Reasons,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode decision: %w", err)
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func writeText(w io.Writer, snap snapshot.Snapshot, r simulation.Report) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Nodes (%d):\n", len(snap.Nodes))
	if len(snap.Nodes) > 0 {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "  NODE\tSTATE\tGPUS\tMESSAGE")
		for _, n := range snap.Nodes {
			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%d\t%s\n", n.Name, n.State, n.GPUs, n.Message)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	b.WriteString("\n")

	// tabwriter pads the GPUS column even when MESSAGE is empty.
	lines := strings.Split(b.String(), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	if _, err := io.WriteString(w, strings.Join(lines, "\n")); err != nil {
		return err
	}
	return simulation.WriteDecisionText(w, r)
}
