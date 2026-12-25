package snapshot

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

const (
	worker1  = "kind-worker"
	worker2  = "kind-worker2"
	worker3  = "kind-worker3"
	movedGPU = "GPU-moved"
)

// series is one GPU as the DCGM exporter labels it in Prometheus.
type series struct {
	node, uuid string
	temp, util string
	free       string // empty: no free memory series
}

// prometheusServer answers instant queries for the DCGM metrics with
// every series, like Prometheus does for an unfiltered metric name.
func prometheusServer(t *testing.T, all []series, observedAt time.Time) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				s.node, s.uuid, observedAt.Unix(), value,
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

func TestBuildWithPrometheusClientAndEngine(t *testing.T) {
	observedAt := testNow.Add(-15 * time.Second)
	server := prometheusServer(t, []series{
		{node: worker1, uuid: "GPU-w1-0", temp: "45", util: "10", free: "20000"},
		{node: worker1, uuid: "GPU-w1-1", temp: "40", util: "5", free: "4000"},
		{node: worker2, uuid: "GPU-w2-0", temp: "50", util: "30", free: "30000"},
		// The same physical GPU also reported under kind-worker3.
		{node: worker2, uuid: movedGPU, temp: "30", util: "0", free: "40000"},
		{node: worker3, uuid: movedGPU, temp: "30", util: "0", free: "40000"},
		// Cordoned Node: never fetched, so its idle GPU cannot win.
		{node: "kind-cordoned", uuid: "GPU-c-0", temp: "25", util: "0", free: "80000"},
		// A label for a Node that is not in the Node list.
		{node: "ghost-node", uuid: "GPU-ghost", temp: "20", util: "0", free: "80000"},
	}, observedAt)

	cordoned := readyNode("kind-cordoned")
	cordoned.Spec.Unschedulable = true
	nodes := []corev1.Node{
		readyNode("kind-control-plane"),
		readyNode(worker1),
		readyNode(worker2),
		readyNode(worker3),
		cordoned,
	}

	b := &Builder{Telemetry: telemetry.NewPrometheusClient(server.URL), Now: fixedClock()}
	snap, err := b.Build(context.Background(), nodes, nil)
	if err != nil {
		t.Fatalf("Build() unexpected error: %v", err)
	}

	wantCandidates := []string{
		"kind-worker/GPU-w1-0", "kind-worker/GPU-w1-1",
		"kind-worker2/GPU-moved", "kind-worker2/GPU-w2-0",
		"kind-worker3/GPU-moved",
	}
	if got := candidateIDs(snap); !slices.Equal(got, wantCandidates) {
		t.Fatalf("Candidates = %v, want %v", got, wantCandidates)
	}
	wantNodes := []NodeStatus{
		{Name: "kind-control-plane", State: NodeNoGPUTelemetry, Message: msgNoGPUs},
		{Name: "kind-cordoned", State: NodeUnschedulable, Message: msgCordoned},
		{Name: worker1, State: NodeIncluded, GPUs: 2},
		{Name: worker2, State: NodeIncluded, GPUs: 2},
		{Name: worker3, State: NodeIncluded, GPUs: 1},
	}
	if !slices.Equal(snap.Nodes, wantNodes) {
		t.Fatalf("Nodes = %+v, want %+v", snap.Nodes, wantNodes)
	}

	req := scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       time.Minute,
		MemoryRequestMiB:      8192,
	}
	decision, err := scheduling.NewEngine().Select(snap.Candidates, req, snap.TakenAt)
	if err != nil {
		t.Fatalf("Select() unexpected error: %v", err)
	}

	if !decision.Found || decision.SelectedNode != worker1 || decision.SelectedGPU != "GPU-w1-0" {
		t.Fatalf("Select() = %+v, want kind-worker/GPU-w1-0", decision)
	}
	wantRejections := []scheduling.Rejection{
		{NodeName: worker1, GPUUUID: "GPU-w1-1", Reason: scheduling.ReasonInsufficientMemory},
		{NodeName: worker2, GPUUUID: movedGPU, Reason: scheduling.ReasonConflictingGPUNode},
		{NodeName: worker3, GPUUUID: movedGPU, Reason: scheduling.ReasonConflictingGPUNode},
	}
	if !slices.Equal(decision.Rejections, wantRejections) {
		t.Fatalf("Rejections = %+v, want %+v", decision.Rejections, wantRejections)
	}
}

func TestBuildPrometheusUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	b := &Builder{Telemetry: telemetry.NewPrometheusClient(server.URL), Now: fixedClock()}
	snap, err := b.Build(context.Background(), []corev1.Node{readyNode(worker1)}, nil)
	if err != nil {
		t.Fatalf("Build() unexpected error: %v", err)
	}
	if len(snap.Candidates) != 0 || snap.Nodes[0].State != NodeTelemetryFailed {
		t.Fatalf("Build() = %+v, want no candidates and TelemetryFailed", snap)
	}
	if !strings.Contains(snap.Nodes[0].Message, "HTTP 503") {
		t.Fatalf("Message = %q, want the HTTP status", snap.Nodes[0].Message)
	}

	// An outage gives an empty snapshot, which the engine reports as no
	// selection rather than an error.
	decision, err := scheduling.NewEngine().Select(snap.Candidates, scheduling.Request{
		MaxTemperatureCelsius: 80,
		MaxUtilizationPercent: 90,
		MaxTelemetryAge:       time.Minute,
	}, snap.TakenAt)
	if err != nil || decision.Found {
		t.Fatalf("Select() = %+v, %v, want Found=false without error", decision, err)
	}
}
