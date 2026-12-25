package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

const (
	controlPlane = "kind-control-plane"
	worker1      = "kind-worker"
	worker2      = "kind-worker2"
	worker3      = "kind-worker3"
	promFlag     = "-prometheus-url"
	unusedURL    = "http://x"
	gpuW2        = "GPU-w2-0"
	formatFlag   = "-format"
	windowFlag   = "-telemetry-window"
	jsonFormat   = "json"
	logFormat    = "log"
	textFormat   = "text"
	tolerFlag    = "-toleration"
	gpuTaintKey  = "nvidia.com/gpu"
)

// gpuSeries is one GPU as the DCGM exporter labels it in Prometheus.
type gpuSeries struct {
	node, uuid       string
	temp, util, free string
}

// demoSeries: kind-worker has the best GPU but is cordoned in
// demoNodes, kind-worker3 has too little free memory for 8192 MiB.
var demoSeries = []gpuSeries{
	{worker1, "GPU-w1-0", "35", "0", "20000"},
	{worker2, gpuW2, "50", "30", "20000"},
	{worker3, "GPU-w3-0", "40", "10", "4096"},
}

// queryMetric returns the DCGM metric an instant, windowed or
// timestamp() query reads, and whether it is a timestamp() query.
func queryMetric(query string) (string, bool) {
	for _, m := range []string{
		telemetry.MetricTemperature,
		telemetry.MetricUtilization,
		telemetry.MetricMemoryFree,
	} {
		if strings.Contains(query, m) {
			return m, strings.Contains(query, "timestamp(")
		}
	}
	return "", false
}

// prometheusServer answers every query with all series, the way
// Prometheus answers an unfiltered metric name: a series' constant
// value for instant and windowed queries, the scrape time (5 s ago)
// for timestamp() queries. Times are read on each request so that
// samples are never in the future. queries, when not nil, records
// every query.
func prometheusServer(t *testing.T, all []gpuSeries, status int, queries ...*[]string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		if len(queries) > 0 {
			mu.Lock()
			*queries[0] = append(*queries[0], query)
			mu.Unlock()
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		observedAt := time.Now().Add(-5 * time.Second).Unix()
		metric, isTimestamp := queryMetric(query)
		var results []string
		for _, s := range all {
			value := map[string]string{
				telemetry.MetricTemperature: s.temp,
				telemetry.MetricUtilization: s.util,
				telemetry.MetricMemoryFree:  s.free,
			}[metric]
			if value == "" {
				continue
			}
			if isTimestamp {
				value = fmt.Sprint(observedAt)
			}
			results = append(results, fmt.Sprintf(
				`{"metric":{"node":%q,"UUID":%q},"value":[%d,%q]}`,
				s.node, s.uuid, observedAt, value,
			))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w,
			`{"status":"success","data":{"resultType":"vector","result":[%s]}}`,
			strings.Join(results, ","),
		)
	}))
	t.Cleanup(server.Close)
	return server
}

func readyNode(name string) corev1.Node {
	return corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
		}},
	}
}

// demoNodes is a kind cluster with a GPU-less control plane and a
// cordoned kind-worker.
func demoNodes() []corev1.Node {
	cordoned := readyNode(worker1)
	cordoned.Spec.Unschedulable = true
	return []corev1.Node{readyNode(worker3), cordoned, readyNode(controlPlane), readyNode(worker2)}
}

// staticLister returns a lister factory for nodes and counts lists.
func staticLister(nodes []corev1.Node, lists *int) newListerFunc {
	return func(string, string) (listNodesFunc, error) {
		return func(context.Context) ([]corev1.Node, error) {
			*lists++
			return nodes, nil
		}, nil
	}
}

type result struct {
	code           int
	stdout, stderr string
	lists          int
}

func runWith(t *testing.T, nodes []corev1.Node, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var r result
	r.code = run(context.Background(), args, &stdout, &stderr, staticLister(nodes, &r.lists))
	r.stdout, r.stderr = stdout.String(), stderr.String()
	return r
}

func TestRunLogLine(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)

	r := runWith(t, demoNodes(), promFlag, server.URL, "-memory-request-mib", "8192")
	if r.code != exitSelected {
		t.Fatalf("exit code = %d, want %d; stderr:\n%s", r.code, exitSelected, r.stderr)
	}
	if strings.Count(r.stdout, "\n") != 1 {
		t.Fatalf("want exactly one log line, got:\n%s", r.stdout)
	}

	var line map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &line); err != nil {
		t.Fatalf("log line is not JSON: %v\n%s", err, r.stdout)
	}
	want := map[string]any{
		"msg":              "GPU scheduling decision",
		"found":            true,
		"selectedNode":     worker2,
		"selectedGPU":      gpuW2,
		"candidates":       float64(2),
		"eligible":         float64(1),
		"rejected":         float64(1),
		"memoryRequestMiB": float64(8192),
		"nodes":            float64(4),
		"nodeStates": map[string]any{
			"Included":       float64(2),
			"NoGPUTelemetry": float64(1),
			"Unschedulable":  float64(1),
		},
		"reasons": map[string]any{"InsufficientMemory": float64(1)},
	}
	for key, wantValue := range want {
		if got := fmt.Sprint(line[key]); got != fmt.Sprint(wantValue) {
			t.Errorf("%s = %s, want %s", key, got, fmt.Sprint(wantValue))
		}
	}
	if _, ok := line["fixture"]; ok {
		t.Error("log line has a fixture key")
	}
	if _, ok := line["time"]; !ok {
		t.Error("log line has no time")
	}
}

func TestRunNoEligibleGPU(t *testing.T) {
	tests := []struct {
		name      string
		series    []gpuSeries
		status    int
		wantCause string
		wantState string
	}{
		{
			name:      "Prometheus unavailable",
			status:    http.StatusServiceUnavailable,
			wantCause: "TelemetryUnavailable",
			wantState: "TelemetryFailed",
		},
		{
			name:      "every GPU over the limits",
			series:    []gpuSeries{{worker2, gpuW2, "90", "95", "20000"}},
			status:    http.StatusOK,
			wantCause: "LimitsExceeded",
			wantState: "Included",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := prometheusServer(t, tt.series, tt.status)

			r := runWith(t, []corev1.Node{readyNode(worker2)}, promFlag, server.URL, formatFlag, "json")
			if r.code != exitNoGPU {
				t.Fatalf("exit code = %d, want %d; stderr:\n%s", r.code, exitNoGPU, r.stderr)
			}

			var out output
			if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
				t.Fatal(err)
			}
			if out.Found || out.NoSelectionCause != tt.wantCause {
				t.Fatalf("found=%v cause=%q, want false %q", out.Found, out.NoSelectionCause, tt.wantCause)
			}
			if len(out.Nodes) != 1 || string(out.Nodes[0].State) != tt.wantState {
				t.Fatalf("nodes = %+v, want one %s Node", out.Nodes, tt.wantState)
			}
		})
	}
}

func TestRunJSON(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)

	r := runWith(t, demoNodes(), promFlag, server.URL, formatFlag, "json")
	if r.code != exitSelected {
		t.Fatalf("exit code = %d; stderr:\n%s", r.code, r.stderr)
	}

	var out map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["expectation"]; ok {
		t.Error("JSON output has fixture expectations")
	}

	var decoded output
	if err := json.Unmarshal([]byte(r.stdout), &decoded); err != nil {
		t.Fatal(err)
	}
	// Without a memory request kind-worker3 is the best schedulable GPU.
	if decoded.Selected == nil || decoded.Selected.NodeName != worker3 {
		t.Fatalf("selected = %+v, want %s", decoded.Selected, worker3)
	}
	names := make([]string, 0, len(decoded.Nodes))
	for _, n := range decoded.Nodes {
		names = append(names, n.Name)
	}
	if want := []string{controlPlane, worker1, worker2, worker3}; !slices.Equal(names, want) {
		t.Fatalf("nodes = %v, want %v", names, want)
	}
	if decoded.TakenAt.IsZero() || decoded.Request.MaxTemperatureCelsius != 80 {
		t.Fatalf("takenAt=%v request=%+v", decoded.TakenAt, decoded.Request)
	}
}

func TestRunText(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)

	r := runWith(t, demoNodes(), promFlag, server.URL, formatFlag, "text", "-memory-request-mib", "8192")
	if r.code != exitSelected {
		t.Fatalf("exit code = %d; stderr:\n%s", r.code, r.stderr)
	}
	for _, want := range []string{
		"Nodes (4):",
		"kind-control-plane  NoGPUTelemetry  0     no GPU samples reported for this Node\n",
		"kind-worker         Unschedulable   0     Node is cordoned\n",
		"kind-worker2        Included        1\n",
		"Request:   max 80 °C, max 90 %, max age 2m0s, memory 8192 MiB",
		"Selected kind-worker2/GPU-w2-0",
		"InsufficientMemory",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("text output lacks %q:\n%s", want, r.stdout)
		}
	}
	for _, unwanted := range []string{"Fixture:", "Expectations:", " \n"} {
		if strings.Contains(r.stdout, unwanted) {
			t.Errorf("text output contains %q:\n%s", unwanted, r.stdout)
		}
	}
}

func TestRunUsageErrors(t *testing.T) {
	t.Setenv(prometheusEnv, "")

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{"help", []string{"-h"}, exitSelected, "usage: scheduling-decision"},
		{"unknown flag", []string{"-bogus"}, exitError, "flag provided but not defined"},
		{"no Prometheus URL", nil, exitError, "-prometheus-url or PROMETHEUS_URL is required"},
		{"unknown format", []string{promFlag, unusedURL, formatFlag, "yaml"}, exitError, `unknown format "yaml"`},
		{"extra argument", []string{promFlag, unusedURL, "node-a"}, exitError, "unexpected arguments"},
		{"zero timeout", []string{promFlag, unusedURL, "-timeout", "0s"}, exitError, "-timeout must be positive"},
		{
			"negative window",
			[]string{promFlag, unusedURL, windowFlag, "-1m"},
			exitError,
			"-telemetry-window must be a non-negative whole number of milliseconds",
		},
		{
			"window below a millisecond step",
			[]string{promFlag, unusedURL, windowFlag, "1500us"},
			exitError,
			"-telemetry-window must be a non-negative whole number of milliseconds",
		},
		{
			"window equal to the age limit",
			[]string{promFlag, unusedURL, windowFlag, "2m"},
			exitError,
			"-telemetry-window 2m0s must be less than -max-telemetry-age 2m0s",
		},
		{
			"default window longer than a shorter age limit",
			[]string{promFlag, unusedURL, "-max-telemetry-age", "30s"},
			exitError,
			"-telemetry-window 1m0s must be less than -max-telemetry-age 30s",
		},
		{
			"tolerance without key",
			[]string{promFlag, unusedURL, "-score-tolerance", "2"},
			exitError,
			"invalid scheduling request",
		},
		{
			"current node without GPU",
			[]string{promFlag, unusedURL, "-current-node", worker2},
			exitError,
			"CurrentPlacement needs a Node name and a GPU UUID",
		},
		{
			"current GPU without node",
			[]string{promFlag, unusedURL, "-current-gpu", gpuW2},
			exitError,
			"CurrentPlacement needs a Node name and a GPU UUID",
		},
		{
			"toleration without effect",
			[]string{promFlag, unusedURL, tolerFlag, gpuTaintKey},
			exitError,
			"needs the form key[=value]:Effect",
		},
		{
			"negative memory request",
			[]string{promFlag, unusedURL, "-memory-request-mib", "-1"},
			exitError,
			"invalid scheduling request",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runWith(t, demoNodes(), tt.args...)
			if r.code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d; stderr:\n%s", r.code, tt.wantCode, r.stderr)
			}
			if !strings.Contains(r.stderr, tt.wantStderr) {
				t.Fatalf("stderr lacks %q:\n%s", tt.wantStderr, r.stderr)
			}
			if r.lists != 0 || r.stdout != "" {
				t.Fatalf("listed Nodes %d times, stdout %q; want neither", r.lists, r.stdout)
			}
		})
	}
}

func TestRunPrometheusURLFromEnv(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)
	t.Setenv(prometheusEnv, server.URL)

	if r := runWith(t, demoNodes()); r.code != exitSelected {
		t.Fatalf("exit code = %d; stderr:\n%s", r.code, r.stderr)
	}
}

func TestRunFailures(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)
	args := []string{promFlag, server.URL}

	t.Run("client setup fails", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, func(string, string) (listNodesFunc, error) {
			return nil, errors.New("no kubeconfig")
		})
		if code != exitError || !strings.Contains(stderr.String(), "Kubernetes client: no kubeconfig") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})

	t.Run("Node list fails", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, func(string, string) (listNodesFunc, error) {
			return func(context.Context) ([]corev1.Node, error) {
				return nil, errors.New("forbidden")
			}, nil
		})
		if code != exitError || !strings.Contains(stderr.String(), "failed to list Nodes: forbidden") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
	})

	t.Run("invalid Node list", func(t *testing.T) {
		r := runWith(t, []corev1.Node{readyNode(worker1), readyNode(worker1)}, args...)
		if r.code != exitError || !strings.Contains(r.stderr, "duplicate Node name") {
			t.Fatalf("code=%d stderr=%q", r.code, r.stderr)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var stdout, stderr bytes.Buffer
		var lists int
		code := run(ctx, args, &stdout, &stderr, staticLister(demoNodes(), &lists))
		if code != exitError || !strings.Contains(stderr.String(), "snapshot interrupted") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want no partial decision", stdout.String())
		}
	})
}

func TestListNodesPages(t *testing.T) {
	clientset := fake.NewClientset()
	pages := map[string]*corev1.NodeList{
		"": {
			ListMeta: metav1.ListMeta{Continue: "page-2"},
			Items:    []corev1.Node{readyNode(worker1)},
		},
		"page-2": {Items: []corev1.Node{readyNode(worker2)}},
	}
	clientset.PrependReactor("list", "nodes", func(action k8stesting.Action) (bool, runtime.Object, error) {
		opts := action.(k8stesting.ListActionImpl).GetListOptions()
		if opts.Limit != nodeListLimit {
			return true, nil, fmt.Errorf("limit = %d", opts.Limit)
		}
		return true, pages[opts.Continue], nil
	})

	nodes, err := listNodes(context.Background(), clientset)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Name != worker1 || nodes[1].Name != worker2 {
		t.Fatalf("nodes = %v", nodes)
	}
	for _, a := range clientset.Actions() {
		if a.GetVerb() != "list" || a.GetResource().Resource != "nodes" {
			t.Fatalf("unexpected API call %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
	if got := len(clientset.Actions()); got != 2 {
		t.Fatalf("%d API calls, want 2", got)
	}
}

// TestKubernetesListerIsReadOnly runs the command against a fake API
// server through a real kubeconfig and records every request.
func TestKubernetesListerIsReadOnly(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		list := corev1.NodeList{
			TypeMeta: metav1.TypeMeta{Kind: "NodeList", APIVersion: "v1"},
			Items:    demoNodes(),
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(api.Close)

	kubeconfig := filepath.Join(t.TempDir(), "config")
	writeKubeconfig(t, kubeconfig, api.URL)
	server := prometheusServer(t, demoSeries, http.StatusOK)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"-kubeconfig", kubeconfig,
		"-context", "demo",
		promFlag, server.URL,
	}, &stdout, &stderr, newKubernetesLister)
	if code != exitSelected {
		t.Fatalf("exit code = %d; stderr:\n%s", code, stderr.String())
	}
	if want := []string{"GET /api/v1/nodes"}; !slices.Equal(requests, want) {
		t.Fatalf("API requests = %v, want %v", requests, want)
	}
}

func TestKubernetesListerErrors(t *testing.T) {
	if _, err := newKubernetesLister(filepath.Join(t.TempDir(), "missing"), ""); err == nil {
		t.Fatal("missing kubeconfig gave no error")
	}

	kubeconfig := filepath.Join(t.TempDir(), "config")
	writeKubeconfig(t, kubeconfig, "http://127.0.0.1:1")
	if _, err := newKubernetesLister(kubeconfig, "no-such-context"); err == nil {
		t.Fatal("unknown context gave no error")
	}
}

func writeKubeconfig(t *testing.T, path, server string) {
	t.Helper()
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: demo
  cluster:
    server: %s
contexts:
- name: demo
  context:
    cluster: demo
    user: demo
users:
- name: demo
  user: {}
`, server)
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunTelemetryWindow(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantQuery   string
		wantWindow  string
		wantText    string
		wantQueries int
	}{
		{
			name:       "default 1m window",
			wantQuery:  "avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_TEMP[60000ms]))",
			wantWindow: "1m0s",
			wantText:   "Telemetry: 1m0s window\n",
			// 6 smoothed readings and 5 scrape times per fetched Node.
			wantQueries: 11,
		},
		{
			name:        "window 0 keeps instant queries",
			args:        []string{windowFlag, "0"},
			wantQuery:   telemetry.MetricTemperature,
			wantWindow:  "0s",
			wantText:    "Telemetry: latest sample\n",
			wantQueries: 5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, format := range []string{"log", "json", "text"} {
				var queries []string
				server := prometheusServer(t, demoSeries, http.StatusOK, &queries)
				args := append([]string{promFlag, server.URL, formatFlag, format}, tt.args...)

				r := runWith(t, []corev1.Node{readyNode(worker2)}, args...)
				if r.code != exitSelected {
					t.Fatalf("%s: exit code = %d; stderr:\n%s", format, r.code, r.stderr)
				}
				if !slices.Contains(queries, tt.wantQuery) || len(queries) != tt.wantQueries {
					t.Fatalf("%s: queries = %q, want %d including %q", format, queries, tt.wantQueries, tt.wantQuery)
				}

				switch format {
				case "log", "json":
					var out map[string]any
					if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
						t.Fatal(err)
					}
					if got := out["telemetryWindow"]; got != tt.wantWindow {
						t.Fatalf("%s: telemetryWindow = %v, want %s", format, got, tt.wantWindow)
					}
				case "text":
					if !strings.HasPrefix(r.stdout, tt.wantText) {
						t.Fatalf("text output does not start with %q:\n%s", tt.wantText, r.stdout)
					}
				}
			}
		})
	}
}

// TestRunWindowUsesScrapeTime checks that a smoothed reading carries
// the scrape time of the latest sample, so MaxTelemetryAge rejects a
// GPU whose exporter stopped being scraped even while Prometheus still
// returns a window average.
func TestRunWindowUsesScrapeTime(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		value := "20"
		if strings.Contains(query, "timestamp(") {
			value = fmt.Sprint(time.Now().Add(-90 * time.Second).Unix())
		}
		_, _ = fmt.Fprintf(w,
			`{"status":"success","data":{"resultType":"vector","result":[`+
				`{"metric":{"node":%q,"UUID":%q},"value":[%d,%q]}]}}`,
			worker2, gpuW2, time.Now().Unix(), value,
		)
	}))
	t.Cleanup(server.Close)

	r := runWith(t, []corev1.Node{readyNode(worker2)},
		promFlag, server.URL, formatFlag, "json", "-max-telemetry-age", "75s")
	if r.code != exitNoGPU {
		t.Fatalf("exit code = %d, want %d; stderr:\n%s", r.code, exitNoGPU, r.stderr)
	}
	var out output
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Rejected) != 1 || out.Rejected[0].Reason != "StaleTelemetry" {
		t.Fatalf("rejected = %+v, want one StaleTelemetry", out.Rejected)
	}
}

func TestRunNoCandidatesCause(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		wantCause   string
		wantSummary string
	}{
		{
			name:        "every fetch failed",
			status:      http.StatusServiceUnavailable,
			wantCause:   "TelemetryUnavailable",
			wantSummary: "No eligible GPU: there are no candidates; the telemetry fetch failed for 2 of 3 Nodes.",
		},
		{
			name:        "no GPU telemetry anywhere",
			status:      http.StatusOK,
			wantCause:   "NoCandidates",
			wantSummary: "No eligible GPU: there are no candidates.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := prometheusServer(t, nil, tt.status)
			cordoned := readyNode(worker1)
			cordoned.Spec.Unschedulable = true
			nodes := []corev1.Node{readyNode(worker2), readyNode(worker3), cordoned}

			r := runWith(t, nodes, promFlag, server.URL)
			if r.code != exitNoGPU {
				t.Fatalf("exit code = %d, want %d; stderr:\n%s", r.code, exitNoGPU, r.stderr)
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(r.stdout), &line); err != nil {
				t.Fatal(err)
			}
			if line["noSelectionCause"] != tt.wantCause {
				t.Fatalf("noSelectionCause = %v, want %s", line["noSelectionCause"], tt.wantCause)
			}

			r = runWith(t, nodes, promFlag, server.URL, formatFlag, "json")
			var out output
			if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
				t.Fatal(err)
			}
			if out.Summary != tt.wantSummary {
				t.Fatalf("summary = %q, want %q", out.Summary, tt.wantSummary)
			}
		})
	}
}

func TestRunCurrentPlacement(t *testing.T) {
	current := []string{"-current-node", worker2, "-current-gpu", gpuW2}
	tests := []struct {
		name         string
		args         []string
		wantSelected string
		wantKept     bool
		wantSummary  string
		wantNote     string
	}{
		{
			// kind-worker3 scores 93, kind-worker2 79: outside the top group.
			name:         "current GPU below the best is not kept",
			args:         current,
			wantSelected: worker3,
			wantSummary:  "The current placement kind-worker2/GPU-w2-0 (79.000) is outside the top group.",
			wantNote:     "current placement, outside the top group",
		},
		{
			name:         "only eligible GPU is the current one",
			args:         append([]string{"-memory-request-mib", "8192"}, current...),
			wantSelected: worker2,
			wantKept:     true,
			wantSummary:  "It was the only eligible GPU. It is the current placement.",
			wantNote:     "selected, current placement",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := prometheusServer(t, demoSeries, http.StatusOK)
			for _, format := range []string{logFormat, jsonFormat, textFormat} {
				args := append([]string{promFlag, server.URL, formatFlag, format}, tt.args...)
				r := runWith(t, demoNodes(), args...)
				if r.code != exitSelected {
					t.Fatalf("%s: exit code = %d; stderr:\n%s", format, r.code, r.stderr)
				}
				switch format {
				case logFormat:
					var line map[string]any
					if err := json.Unmarshal([]byte(r.stdout), &line); err != nil {
						t.Fatal(err)
					}
					if line["selectedNode"] != tt.wantSelected || line["currentKept"] != tt.wantKept {
						t.Fatalf("log selectedNode = %v, currentKept = %v; want %s, %v",
							line["selectedNode"], line["currentKept"], tt.wantSelected, tt.wantKept)
					}
				case jsonFormat:
					var out struct {
						Request struct {
							CurrentPlacement struct{ NodeName, GPUUUID string }
						}
						Summary string
					}
					if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
						t.Fatal(err)
					}
					if p := out.Request.CurrentPlacement; p.NodeName != worker2 || p.GPUUUID != gpuW2 {
						t.Fatalf("json request.currentPlacement = %+v", p)
					}
					if !strings.HasSuffix(out.Summary, tt.wantSummary) {
						t.Fatalf("json summary = %q, want suffix %q", out.Summary, tt.wantSummary)
					}
				case textFormat:
					if !strings.Contains(r.stdout, "current kind-worker2/GPU-w2-0") ||
						!strings.Contains(r.stdout, tt.wantNote) {
						t.Fatalf("text lacks the placement or note %q:\n%s", tt.wantNote, r.stdout)
					}
				}
			}
		})
	}
}

func TestRunJSONMetrics(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)
	r := runWith(t, demoNodes(), promFlag, server.URL, formatFlag, jsonFormat, "-memory-request-mib", "8192")
	if r.code != exitSelected {
		t.Fatalf("exit code = %d; stderr:\n%s", r.code, r.stderr)
	}
	var out struct {
		Metrics []metricSeries `json:"metrics"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, m := range out.Metrics {
		key := m.Name
		if len(m.Labels) > 0 {
			key += fmt.Sprint(m.Labels)
		}
		switch {
		case m.Value != nil:
			got[key] = fmt.Sprint(*m.Value)
		case m.Count != nil:
			got[key] = fmt.Sprintf("count=%d", *m.Count)
			if m.Name != "hymio_gpu_scheduling_decision_duration_seconds" {
				got[key] += fmt.Sprintf(" sum=%g", *m.Sum)
			}
		}
	}
	// kind-worker2 is the only eligible GPU; kind-worker3 lacks memory.
	decisions := "hymio_gpu_scheduling_decisions_total" +
		fmt.Sprint(map[string]string{"cause": "none", "result": "selected"})
	rejections := "hymio_gpu_scheduling_rejections_total" +
		fmt.Sprint(map[string]string{"reason": scheduling.ReasonInsufficientMemory})
	want := map[string]string{
		decisions:                         "1",
		rejections:                        "1",
		"hymio_gpu_scheduling_candidates": "count=1 sum=2",
		"hymio_gpu_scheduling_eligible_candidates":       "count=1 sum=1",
		"hymio_gpu_scheduling_selected_score":            "count=1 sum=79",
		"hymio_gpu_scheduling_top_group_size":            "count=1 sum=1",
		"hymio_gpu_scheduling_decision_margin":           "count=0 sum=0",
		"hymio_gpu_scheduling_decision_duration_seconds": "count=1",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("metrics = %v, want exactly %v", got, want)
	}
}

func TestRunMetricsOnlyInJSON(t *testing.T) {
	server := prometheusServer(t, demoSeries, http.StatusOK)
	for _, format := range []string{logFormat, textFormat} {
		r := runWith(t, demoNodes(), promFlag, server.URL, formatFlag, format)
		if strings.Contains(r.stdout, "hymio_gpu_scheduling_") {
			t.Fatalf("%s output contains metrics:\n%s", format, r.stdout)
		}
	}
}

func TestTolerationsFlag(t *testing.T) {
	const shortKey = "gpu"
	tests := []struct {
		value   string
		want    corev1.Toleration
		wantErr string
	}{
		{value: "nvidia.com/gpu:NoSchedule", want: corev1.Toleration{
			Key: gpuTaintKey, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule,
		}},
		{value: "gpu=present:NoExecute", want: corev1.Toleration{
			Key: shortKey, Operator: corev1.TolerationOpEqual, Value: "present", Effect: corev1.TaintEffectNoExecute,
		}},
		{value: "gpu=:PreferNoSchedule", want: corev1.Toleration{
			Key: shortKey, Operator: corev1.TolerationOpEqual, Effect: corev1.TaintEffectPreferNoSchedule,
		}},
		{value: "gpu:", want: corev1.Toleration{Key: shortKey, Operator: corev1.TolerationOpExists}},
		{value: ":", want: corev1.Toleration{Operator: corev1.TolerationOpExists}},
		{value: "gpu", wantErr: "needs the form key[=value]:Effect"},
		{value: "gpu:Sometimes", wantErr: `unknown effect "Sometimes"`},
		{value: "=present:NoSchedule", wantErr: "needs a key with a value"},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			var f tolerationsFlag
			err := f.Set(tt.value)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Set(%q) error = %v, want %q", tt.value, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(f) != 1 || f[0] != tt.want {
				t.Fatalf("Set(%q) = %+v, want %+v", tt.value, f, tt.want)
			}
		})
	}

	var f tolerationsFlag
	for _, v := range []string{"a:NoSchedule", "b=c:"} {
		if err := f.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.String(); got != "a:NoSchedule,b=c:" {
		t.Fatalf("String() = %q", got)
	}
}

// TestRunTolerations taints kind-worker3, the demo winner: without a
// toleration it is skipped and not queried, with one it wins again.
func TestRunTolerations(t *testing.T) {
	nodes := demoNodes()
	nodes[0].Spec.Taints = []corev1.Taint{{Key: gpuTaintKey, Value: "present", Effect: corev1.TaintEffectNoSchedule}}

	tests := []struct {
		name          string
		args          []string
		wantSelected  string
		wantUntolered float64
	}{
		{name: "untolerated", wantSelected: worker2, wantUntolered: 1},
		{name: "tolerated with Exists", args: []string{tolerFlag, "nvidia.com/gpu:NoSchedule"}, wantSelected: worker3},
		{
			name:         "tolerated with Equal",
			args:         []string{tolerFlag, "other:", tolerFlag, "nvidia.com/gpu=present:"},
			wantSelected: worker3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := prometheusServer(t, demoSeries, http.StatusOK)
			r := runWith(t, nodes, append([]string{promFlag, server.URL}, tt.args...)...)
			if r.code != exitSelected {
				t.Fatalf("exit code = %d; stderr:\n%s", r.code, r.stderr)
			}
			var line struct {
				SelectedNode string             `json:"selectedNode"`
				NodeStates   map[string]float64 `json:"nodeStates"`
			}
			if err := json.Unmarshal([]byte(r.stdout), &line); err != nil {
				t.Fatal(err)
			}
			if line.SelectedNode != tt.wantSelected || line.NodeStates["Untolerated"] != tt.wantUntolered {
				t.Fatalf("selectedNode = %s, nodeStates = %v; want %s with %v Untolerated",
					line.SelectedNode, line.NodeStates, tt.wantSelected, tt.wantUntolered)
			}
		})
	}
}
