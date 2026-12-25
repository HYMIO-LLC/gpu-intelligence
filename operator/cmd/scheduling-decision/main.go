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
//	go run ./cmd/scheduling-decision -telemetry-window 0   # latest sample only
//	go run ./cmd/scheduling-decision -current-node kind-worker2 -current-gpu GPU-0
//	go run ./cmd/scheduling-decision -toleration nvidia.com/gpu:NoSchedule
//
// Telemetry is smoothed over -telemetry-window (default 1m): window
// averages for temperature and utilization, the window peak for the
// temperature limit, the lowest free memory of the window, and the
// scrape time of the latest sample as the observation time. The window
// must be shorter than -max-telemetry-age.
//
// Nodes with a NoSchedule or NoExecute taint that the workload does
// not tolerate are skipped (state Untolerated) and not queried.
// -toleration adds one toleration: key=value:Effect, or key:Effect for
// any value; an empty Effect matches every effect. Repeat the flag for
// several tolerations.
//
// -current-node and -current-gpu name the GPU the workload already
// uses. It is kept while it is eligible and in the top group (within
// -score-tolerance of the best score); otherwise the normal winner is
// selected. Both flags or neither must be set.
//
// The log format (default) prints one structured JSON line: the
// decision log fields of package explain plus the telemetry
// window and the Node counts per snapshot state.
//
// The json format also prints the hymio_gpu_scheduling_* metrics of
// this one decision, recorded into a registry of the command's own:
// nothing is served. Histograms are printed as count and sum.
//
// When there are no candidates and at least one Node's telemetry fetch
// failed, the no-selection cause is TelemetryUnavailable rather than
// NoCandidates, which is kept for a cluster without GPU telemetry.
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

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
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
	defaultWindow  = time.Minute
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
	window        time.Duration
	tolerations   tolerationsFlag
	request       scheduling.Request
}

// tolerationsFlag collects repeated -toleration flags.
type tolerationsFlag []corev1.Toleration

// String implements flag.Value.
func (f *tolerationsFlag) String() string {
	parts := make([]string, 0, len(*f))
	for _, t := range *f {
		s := t.Key
		if t.Operator == corev1.TolerationOpEqual {
			s += "=" + t.Value
		}
		parts = append(parts, s+":"+string(t.Effect))
	}
	return strings.Join(parts, ",")
}

// Set implements flag.Value. It parses key=value:Effect (Equal) or
// key:Effect (Exists); an empty Effect tolerates every effect, and an
// empty key with Exists tolerates every taint.
func (f *tolerationsFlag) Set(value string) error {
	spec, effect, ok := cutLast(value, ":")
	if !ok {
		return fmt.Errorf("toleration %q needs the form key[=value]:Effect", value)
	}
	t := corev1.Toleration{Effect: corev1.TaintEffect(effect), Operator: corev1.TolerationOpExists}
	switch t.Effect {
	case "", corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute, corev1.TaintEffectPreferNoSchedule:
	default:
		return fmt.Errorf("toleration %q has unknown effect %q", value, effect)
	}
	if key, val, equal := strings.Cut(spec, "="); equal {
		if key == "" {
			return fmt.Errorf("toleration %q needs a key with a value", value)
		}
		t.Key, t.Operator, t.Value = key, corev1.TolerationOpEqual, val
	} else {
		t.Key = spec
	}
	*f = append(*f, t)
	return nil
}

// cutLast slices s around the last separator.
func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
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
	// A window as long as the age limit would average in readings the
	// request rejects as stale.
	if opts.window >= opts.request.MaxTelemetryAge {
		_, _ = fmt.Fprintf(stderr, "-telemetry-window %v must be less than -max-telemetry-age %v\n",
			opts.window, opts.request.MaxTelemetryAge)
		return exitError
	}

	list, err := newLister(opts.kubeconfig, opts.kubeContext)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Kubernetes client: %v\n", err)
		return exitError
	}

	registry := prometheus.NewRegistry()
	metrics := explain.NewSchedulingMetrics(registry)
	started := time.Now()

	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	nodes, err := list(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "failed to list Nodes: %v\n", err)
		return exitError
	}

	client := telemetry.NewPrometheusClient(opts.prometheusURL)
	client.Window = opts.window
	snap, err := snapshot.NewBuilder(client).Build(ctx, nodes, opts.tolerations)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "failed to build snapshot: %v\n", err)
		return exitError
	}

	report, err := explain.Explain(snap.Candidates, opts.request, snap.TakenAt, scheduling.NewEngine())
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}
	d := decision{snap: snap, report: withSnapshotCause(report, snap), window: opts.window}
	metrics.Observe(d.report, time.Since(started))
	if d.metrics, err = gatherMetrics(registry); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}

	write := map[string]func(io.Writer, decision) error{
		"log":  writeLog,
		"json": writeJSON,
		"text": writeText,
	}[opts.format]
	if err := write(stdout, d); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}

	if !report.Found {
		return exitNoGPU
	}
	return exitSelected
}

// decision is one explained live decision and its inputs.
type decision struct {
	snap    snapshot.Snapshot
	report  explain.Report
	window  time.Duration
	metrics []metricSeries
}

// metricSeries is one series of the decision's metrics: Value for a
// counter, Count and Sum for a histogram.
type metricSeries struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels,omitempty"`
	Value  *float64          `json:"value,omitempty"`
	Count  *uint64           `json:"count,omitempty"`
	Sum    *float64          `json:"sum,omitempty"`
}

// gatherMetrics flattens the registry into series, sorted by name and
// then labels as Gather returns them.
func gatherMetrics(reg prometheus.Gatherer) ([]metricSeries, error) {
	families, err := reg.Gather()
	if err != nil {
		return nil, fmt.Errorf("failed to gather metrics: %w", err)
	}
	var out []metricSeries
	for _, f := range families {
		for _, m := range f.GetMetric() {
			s := metricSeries{Name: f.GetName()}
			for _, l := range m.GetLabel() {
				if s.Labels == nil {
					s.Labels = map[string]string{}
				}
				s.Labels[l.GetName()] = l.GetValue()
			}
			switch f.GetType() {
			case dto.MetricType_COUNTER:
				v := m.GetCounter().GetValue()
				s.Value = &v
			case dto.MetricType_HISTOGRAM:
				count, sum := m.GetHistogram().GetSampleCount(), m.GetHistogram().GetSampleSum()
				s.Count, s.Sum = &count, &sum
			default:
				continue // the scheduling metrics are counters and histograms only
			}
			out = append(out, s)
		}
	}
	return out, nil
}

// withSnapshotCause tells "every telemetry fetch failed" apart from a
// cluster without GPU telemetry. The engine sees no candidates in both
// cases; only the snapshot knows that a fetch failed.
func withSnapshotCause(r explain.Report, snap snapshot.Snapshot) explain.Report {
	failed := snap.StateCounts()[snapshot.NodeTelemetryFailed]
	if r.Found || r.Candidates > 0 || failed == 0 {
		return r
	}
	r.NoSelectionCause = explain.CauseTelemetryUnavailable
	r.Summary = fmt.Sprintf(
		"No eligible GPU: there are no candidates; the telemetry fetch failed for %d of %d Nodes.",
		failed, len(snap.Nodes))
	return r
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
	fs.DurationVar(&opts.window, "telemetry-window", defaultWindow,
		"smoothing window for GPU telemetry, shorter than -max-telemetry-age; 0 uses the latest sample")
	fs.Var(&opts.tolerations, "toleration",
		"workload toleration key[=value]:Effect (key:Effect means Exists); repeat for more")

	req := &opts.request
	fs.Float64Var(&req.MaxTemperatureCelsius, "max-temperature-celsius",
		scheduling.DefaultMaxTemperatureCelsius, "highest eligible GPU temperature")
	fs.Float64Var(&req.MaxUtilizationPercent, "max-utilization-percent",
		scheduling.DefaultMaxUtilizationPercent, "highest eligible GPU utilization")
	fs.DurationVar(&req.MaxTelemetryAge, "max-telemetry-age", scheduling.DefaultMaxTelemetryAge, "oldest usable reading")
	fs.Float64Var(&req.MemoryRequestMiB, "memory-request-mib", 0,
		"GPU memory the workload needs; 0 skips the memory check")
	fs.StringVar(&req.TieBreakKey, "tie-break-key", "", "workload identity for the tie-break, for example a Pod UID")
	fs.Float64Var(&req.ScoreTolerance, "score-tolerance", 0,
		"score points within the best that compete; needs -tie-break-key")
	fs.StringVar(&req.CurrentPlacement.NodeName, "current-node", "",
		"Node of the workload's current GPU; needs -current-gpu")
	fs.StringVar(&req.CurrentPlacement.GPUUUID, "current-gpu", "",
		"UUID of the workload's current GPU, kept while in the top group; needs -current-node")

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
	case opts.window < 0 || opts.window%time.Millisecond != 0:
		problem = "-telemetry-window must be a non-negative whole number of milliseconds"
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

// logValues are the decision log fields plus the telemetry window and
// the snapshot Node counts. The keys stay bounded: one count per Node
// state, never one per Node.
func logValues(d decision) []any {
	states := map[string]int{}
	for state, n := range d.snap.StateCounts() {
		states[string(state)] = n
	}
	return append(d.report.LogValues(),
		"telemetryWindow", d.window.String(),
		"nodes", len(d.snap.Nodes),
		"nodeStates", states,
	)
}

func writeLog(w io.Writer, d decision) error {
	logger := slog.New(slog.NewJSONHandler(w, nil))
	logger.Info(explain.DecisionLogMessage, logValues(d)...)
	return nil
}

// output is the JSON document: the snapshot Nodes and the explained
// decision. Fixture expectations do not apply to a live decision and
// are left out.
type output struct {
	TakenAt          time.Time             `json:"takenAt"`
	TelemetryWindow  explain.Duration      `json:"telemetryWindow"`
	Request          explain.Request       `json:"request"`
	Nodes            []snapshot.NodeStatus `json:"nodes"`
	Candidates       int                   `json:"candidates"`
	Found            bool                  `json:"found"`
	Selected         *explain.RankedGPU    `json:"selected,omitempty"`
	Summary          string                `json:"summary"`
	NoSelectionCause string                `json:"noSelectionCause,omitempty"`
	Ranking          []explain.RankedGPU   `json:"ranking"`
	Rejected         []explain.RejectedGPU `json:"rejected"`
	Reasons          map[string]int        `json:"reasons"`
	Metrics          []metricSeries        `json:"metrics"`
}

func writeJSON(w io.Writer, d decision) error {
	snap, r := d.snap, d.report
	data, err := json.MarshalIndent(output{
		TakenAt:          snap.TakenAt,
		TelemetryWindow:  explain.Duration(d.window),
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
		Metrics:          d.metrics,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode decision: %w", err)
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func writeText(w io.Writer, d decision) error {
	snap, r := d.snap, d.report
	var b bytes.Buffer
	if d.window > 0 {
		fmt.Fprintf(&b, "Telemetry: %v window\n\n", d.window)
	} else {
		b.WriteString("Telemetry: latest sample\n\n")
	}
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
	return explain.WriteText(w, r)
}
