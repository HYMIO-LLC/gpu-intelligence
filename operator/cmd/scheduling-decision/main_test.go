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

// prometheusServer answers every instant query with all series, the
// way Prometheus answers an unfiltered metric name. observedAt is read
// on each request so that samples are never in the future.
func prometheusServer(t *testing.T, all []gpuSeries, status int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		observedAt := time.Now().Add(-5 * time.Second).Unix()
		var results []string
		for _, s := range all {
			value := map[string]string{
				telemetry.MetricTemperature: s.temp,
				telemetry.MetricUtilization: s.util,
				telemetry.MetricMemoryFree:  s.free,
			}[r.URL.Query().Get("query")]
			if value == "" {
				continue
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
			wantCause: "NoCandidates",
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
			"tolerance without key",
			[]string{promFlag, unusedURL, "-score-tolerance", "2"},
			exitError,
			"invalid scheduling request",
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
