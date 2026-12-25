package snapshot

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

var testNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

const (
	gpuTaintKey = "nvidia.com/gpu"
	nodeA       = "node-a"
	nodeC       = "node-c"
	nodeD       = "node-d"
)

// fakeClient serves fixed samples per Node and records fetched Nodes.
type fakeClient struct {
	mu      sync.Mutex
	samples map[string][]telemetry.Sample
	errs    map[string]error
	fetched []string
}

var _ telemetry.Client = (*fakeClient)(nil)

func (f *fakeClient) FetchNode(
	ctx context.Context,
	nodeName string,
) ([]telemetry.Sample, error) {
	f.mu.Lock()
	f.fetched = append(f.fetched, nodeName)
	f.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.errs[nodeName]; err != nil {
		return nil, err
	}
	return f.samples[nodeName], nil
}

func readyNode(name string) corev1.Node {
	return corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse},
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
		}},
	}
}

func withReady(n corev1.Node, status corev1.ConditionStatus) corev1.Node {
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}}
	return n
}

func sample(node, uuid string) telemetry.Sample {
	at := testNow.Add(-15 * time.Second)
	return telemetry.Sample{
		NodeName:           node,
		GPUUUID:            uuid,
		TemperatureCelsius: &telemetry.Reading{Value: 50, ObservedAt: at},
		UtilizationPercent: &telemetry.Reading{Value: 20, ObservedAt: at},
	}
}

func fixedClock() func() time.Time {
	return func() time.Time { return testNow }
}

func candidateIDs(s Snapshot) []string {
	ids := make([]string, 0, len(s.Candidates))
	for _, c := range s.Candidates {
		ids = append(ids, c.Sample.NodeName+"/"+c.Sample.GPUUUID)
	}
	return ids
}

func TestBuildNodeStates(t *testing.T) {
	deleting := readyNode("node-deleting")
	deleting.DeletionTimestamp = &metav1.Time{Time: testNow}

	cordoned := readyNode("node-cordoned")
	cordoned.Spec.Unschedulable = true

	cordonedNotReady := withReady(readyNode("node-cordoned-notready"), corev1.ConditionFalse)
	cordonedNotReady.Spec.Unschedulable = true

	noConditions := readyNode("node-no-conditions")
	noConditions.Status.Conditions = nil

	tainted := readyNode("node-tainted")
	tainted.Spec.Taints = []corev1.Taint{{
		Key: gpuTaintKey, Effect: corev1.TaintEffectNoSchedule,
	}}

	tests := []struct {
		name        string
		node        corev1.Node
		samples     []telemetry.Sample
		err         error
		wantState   NodeState
		wantGPUs    int
		wantFetched bool
		wantMessage string
	}{
		{
			name:        "ready node with GPUs",
			node:        readyNode(nodeA),
			samples:     []telemetry.Sample{sample(nodeA, "GPU-a0"), sample(nodeA, "GPU-a1")},
			wantState:   NodeIncluded,
			wantGPUs:    2,
			wantFetched: true,
		},
		{
			name:        "ready condition false",
			node:        withReady(readyNode("node-b"), corev1.ConditionFalse),
			samples:     []telemetry.Sample{sample("node-b", "GPU-b0")},
			wantState:   NodeNotReady,
			wantMessage: "Ready condition is False",
		},
		{
			name:        "ready condition unknown",
			node:        withReady(readyNode("node-b"), corev1.ConditionUnknown),
			wantState:   NodeNotReady,
			wantMessage: "Ready condition is Unknown",
		},
		{
			name:        "ready condition missing",
			node:        noConditions,
			wantState:   NodeNotReady,
			wantMessage: msgReadyMissing,
		},
		{
			name:        "cordoned",
			node:        cordoned,
			samples:     []telemetry.Sample{sample("node-cordoned", "GPU-c0")},
			wantState:   NodeUnschedulable,
			wantMessage: msgCordoned,
		},
		{
			name:        "cordoned is reported before not ready",
			node:        cordonedNotReady,
			wantState:   NodeUnschedulable,
			wantMessage: msgCordoned,
		},
		{
			name:        "being deleted",
			node:        deleting,
			wantState:   NodeTerminating,
			wantMessage: msgTerminating,
		},
		{
			name:        "untolerated taint",
			node:        tainted,
			samples:     []telemetry.Sample{sample("node-tainted", "GPU-t0")},
			wantState:   NodeUntolerated,
			wantMessage: "taint nvidia.com/gpu:NoSchedule is not tolerated",
		},
		{
			name:        "telemetry error",
			node:        readyNode("node-e"),
			err:         errors.New("Prometheus returned HTTP 503"),
			wantState:   NodeTelemetryFailed,
			wantFetched: true,
			wantMessage: "telemetry fetch failed: Prometheus returned HTTP 503",
		},
		{
			name:        "no GPU samples",
			node:        readyNode("node-cpu"),
			wantState:   NodeNoGPUTelemetry,
			wantFetched: true,
			wantMessage: msgNoGPUs,
		},
		{
			name: "sample labelled with another node drops the whole node",
			node: readyNode("node-f"),
			samples: []telemetry.Sample{
				sample("node-f", "GPU-f0"),
				sample("node-g", "GPU-g0"),
			},
			wantState:   NodeTelemetryFailed,
			wantFetched: true,
			wantMessage: `telemetry returned a sample for Node "node-g"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeClient{
				samples: map[string][]telemetry.Sample{tt.node.Name: tt.samples},
				errs:    map[string]error{tt.node.Name: tt.err},
			}
			b := &Builder{Telemetry: client, Now: fixedClock()}

			snap, err := b.Build(context.Background(), []corev1.Node{tt.node}, nil)
			if err != nil {
				t.Fatalf("Build() unexpected error: %v", err)
			}

			want := NodeStatus{
				Name:    tt.node.Name,
				State:   tt.wantState,
				GPUs:    tt.wantGPUs,
				Message: tt.wantMessage,
			}
			if len(snap.Nodes) != 1 || snap.Nodes[0] != want {
				t.Fatalf("Nodes = %+v, want [%+v]", snap.Nodes, want)
			}
			if len(snap.Candidates) != tt.wantGPUs {
				t.Fatalf("Candidates = %v, want %d", candidateIDs(snap), tt.wantGPUs)
			}
			if got := len(client.fetched) == 1; got != tt.wantFetched {
				t.Fatalf("fetched %v, want fetched=%v", client.fetched, tt.wantFetched)
			}
		})
	}
}

func TestBuildMixedClusterSortedAndOrderIndependent(t *testing.T) {
	client := &fakeClient{
		samples: map[string][]telemetry.Sample{
			nodeC:    {sample(nodeC, "GPU-c1"), sample(nodeC, "GPU-c0")},
			nodeA:    {sample(nodeA, "GPU-a0")},
			"node-b": {sample("node-b", "GPU-b0")},
		},
		errs: map[string]error{nodeD: errors.New("timeout")},
	}
	nodes := []corev1.Node{
		readyNode(nodeC),
		withReady(readyNode("node-b"), corev1.ConditionFalse),
		readyNode(nodeD),
		readyNode(nodeA),
		readyNode("node-e"),
	}

	wantCandidates := []string{"node-a/GPU-a0", "node-c/GPU-c0", "node-c/GPU-c1"}
	wantStates := []NodeState{
		NodeIncluded, NodeNotReady, NodeIncluded, NodeTelemetryFailed, NodeNoGPUTelemetry,
	}
	wantCounts := map[NodeState]int{
		NodeIncluded: 2, NodeNotReady: 1, NodeTelemetryFailed: 1, NodeNoGPUTelemetry: 1,
	}

	reversed := slices.Clone(nodes)
	slices.Reverse(reversed)

	for _, perm := range [][]corev1.Node{nodes, reversed} {
		client.fetched = nil
		input := slices.Clone(perm)

		snap, err := (&Builder{Telemetry: client, Now: fixedClock()}).Build(context.Background(), perm, nil)
		if err != nil {
			t.Fatalf("Build() unexpected error: %v", err)
		}

		if got := candidateIDs(snap); !slices.Equal(got, wantCandidates) {
			t.Fatalf("Candidates = %v, want %v", got, wantCandidates)
		}
		var names []string
		var states []NodeState
		for _, n := range snap.Nodes {
			names = append(names, n.Name)
			states = append(states, n.State)
		}
		if want := []string{nodeA, "node-b", nodeC, nodeD, "node-e"}; !slices.Equal(names, want) {
			t.Fatalf("Node order = %v, want %v", names, want)
		}
		if !slices.Equal(states, wantStates) {
			t.Fatalf("Node states = %v, want %v", states, wantStates)
		}
		if got := snap.StateCounts(); !maps.Equal(got, wantCounts) {
			t.Fatalf("StateCounts() = %v, want %v", got, wantCounts)
		}
		if want := []string{nodeA, nodeC, nodeD, "node-e"}; !slices.Equal(client.fetched, want) {
			t.Fatalf("fetched %v, want %v (name order, ready Nodes only)", client.fetched, want)
		}
		if !slices.EqualFunc(perm, input, func(a, b corev1.Node) bool { return a.Name == b.Name }) {
			t.Fatal("Build() modified the input slice")
		}
	}
}

func TestBuildInvalidInput(t *testing.T) {
	client := &fakeClient{}
	tests := []struct {
		name    string
		builder *Builder
		nodes   []corev1.Node
		wantErr string
	}{
		{
			name:    "no telemetry client",
			builder: &Builder{},
			nodes:   []corev1.Node{readyNode(nodeA)},
			wantErr: "telemetry client is required",
		},
		{
			name:    "empty node name",
			builder: NewBuilder(client),
			nodes:   []corev1.Node{readyNode("")},
			wantErr: `invalid Node name: ""`,
		},
		{
			name:    "padded node name",
			builder: NewBuilder(client),
			nodes:   []corev1.Node{readyNode("node-a ")},
			wantErr: `invalid Node name: "node-a "`,
		},
		{
			name:    "node listed twice",
			builder: NewBuilder(client),
			nodes:   []corev1.Node{readyNode(nodeA), readyNode("node-b"), readyNode(nodeA)},
			wantErr: "duplicate Node name: node-a",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client.fetched = nil
			_, err := tt.builder.Build(context.Background(), tt.nodes, nil)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("Build() error = %v, want %q", err, tt.wantErr)
			}
			if len(client.fetched) != 0 {
				t.Fatalf("fetched %v before validating input", client.fetched)
			}
		})
	}
}

func TestBuildEmptyNodeList(t *testing.T) {
	for _, nodes := range [][]corev1.Node{nil, {}} {
		snap, err := (&Builder{Telemetry: &fakeClient{}, Now: fixedClock()}).Build(context.Background(), nodes, nil)
		if err != nil {
			t.Fatalf("Build(%v) unexpected error: %v", nodes, err)
		}
		if len(snap.Candidates) != 0 || len(snap.Nodes) != 0 || !snap.TakenAt.Equal(testNow) {
			t.Fatalf("Build(%v) = %+v, want an empty snapshot at testNow", nodes, snap)
		}
	}
}

func TestBuildContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client := &fakeClient{samples: map[string][]telemetry.Sample{
		nodeA: {sample(nodeA, "GPU-a0")},
	}}
	_, err := NewBuilder(client).Build(ctx, []corev1.Node{readyNode(nodeA)}, nil)
	if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "snapshot interrupted") {
		t.Fatalf("Build() error = %v, want snapshot interrupted wrapping context.Canceled", err)
	}
}

// clockClient records whether the clock was read before a fetch.
type clockClient struct {
	clockRead bool
	readEarly bool
}

func (c *clockClient) FetchNode(
	_ context.Context,
	nodeName string,
) ([]telemetry.Sample, error) {
	if c.clockRead {
		c.readEarly = true
	}
	return []telemetry.Sample{sample(nodeName, "GPU-"+nodeName)}, nil
}

func TestBuildReadsClockAfterFetches(t *testing.T) {
	client := &clockClient{}
	b := &Builder{
		Telemetry: client,
		Now: func() time.Time {
			client.clockRead = true
			return testNow
		},
	}

	snap, err := b.Build(context.Background(), []corev1.Node{readyNode(nodeA), readyNode("node-b")}, nil)
	if err != nil {
		t.Fatalf("Build() unexpected error: %v", err)
	}
	if client.readEarly {
		t.Fatal("clock was read before the last telemetry fetch")
	}
	if !snap.TakenAt.Equal(testNow) {
		t.Fatalf("TakenAt = %v, want %v", snap.TakenAt, testNow)
	}
}

func TestBuildDefaultClock(t *testing.T) {
	before := time.Now()
	snap, err := NewBuilder(&fakeClient{}).Build(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Build() unexpected error: %v", err)
	}
	if snap.TakenAt.Before(before) || snap.TakenAt.After(time.Now()) {
		t.Fatalf("TakenAt = %v, want the wall clock", snap.TakenAt)
	}
}

func TestBuildDoesNotShareSampleSlices(t *testing.T) {
	served := []telemetry.Sample{sample(nodeA, "GPU-a1"), sample(nodeA, "GPU-a0")}
	client := &fakeClient{samples: map[string][]telemetry.Sample{nodeA: served}}

	snap, err := (&Builder{Telemetry: client, Now: fixedClock()}).Build(context.Background(), []corev1.Node{readyNode(nodeA)}, nil)
	if err != nil {
		t.Fatalf("Build() unexpected error: %v", err)
	}
	if got := candidateIDs(snap); !slices.Equal(got, []string{"node-a/GPU-a0", "node-a/GPU-a1"}) {
		t.Fatalf("Candidates = %v, want sorted", got)
	}
	if served[0].GPUUUID != "GPU-a1" {
		t.Fatal("Build() reordered the client's slice")
	}
}

// tolerationNode is the Node name of the toleration cases.
const tolerationNode = "n1"

func taintedNode(taints ...corev1.Taint) corev1.Node {
	n := readyNode(tolerationNode)
	n.Spec.Taints = taints
	return n
}

func TestBuildTolerations(t *testing.T) {
	const wantGPUTaint = "taint nvidia.com/gpu=present:NoSchedule is not tolerated"
	gpuTaint := corev1.Taint{Key: gpuTaintKey, Value: "present", Effect: corev1.TaintEffectNoSchedule}
	evict := corev1.Taint{Key: "maintenance", Effect: corev1.TaintEffectNoExecute}
	soft := corev1.Taint{Key: "spot", Value: "true", Effect: corev1.TaintEffectPreferNoSchedule}
	tolerateGPU := corev1.Toleration{
		Key: gpuTaintKey, Operator: corev1.TolerationOpEqual, Value: "present", Effect: corev1.TaintEffectNoSchedule,
	}

	tests := []struct {
		name        string
		node        corev1.Node
		tolerations []corev1.Toleration
		wantState   NodeState
		wantMessage string
	}{
		{name: "no taints", node: readyNode(tolerationNode), wantState: NodeIncluded},
		{name: "PreferNoSchedule is ignored", node: taintedNode(soft), wantState: NodeIncluded},
		{
			name: "NoSchedule without toleration", node: taintedNode(gpuTaint),
			wantState: NodeUntolerated, wantMessage: wantGPUTaint,
		},
		{
			name: "NoExecute without toleration", node: taintedNode(evict),
			wantState: NodeUntolerated, wantMessage: "taint maintenance:NoExecute is not tolerated",
		},
		{
			name: "Equal toleration", node: taintedNode(gpuTaint),
			tolerations: []corev1.Toleration{tolerateGPU}, wantState: NodeIncluded,
		},
		{
			name: "Equal toleration with another value", node: taintedNode(gpuTaint),
			tolerations: []corev1.Toleration{{Key: gpuTaintKey, Value: "absent", Effect: corev1.TaintEffectNoSchedule}},
			wantState:   NodeUntolerated, wantMessage: wantGPUTaint,
		},
		{
			name: "Exists toleration for every effect", node: taintedNode(gpuTaint),
			tolerations: []corev1.Toleration{{Key: gpuTaintKey, Operator: corev1.TolerationOpExists}},
			wantState:   NodeIncluded,
		},
		{
			name: "empty key with Exists tolerates everything", node: taintedNode(gpuTaint, evict),
			tolerations: []corev1.Toleration{{Operator: corev1.TolerationOpExists}}, wantState: NodeIncluded,
		},
		{
			name: "toleration for another effect", node: taintedNode(gpuTaint),
			tolerations: []corev1.Toleration{{
				Key: gpuTaintKey, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute,
			}},
			wantState: NodeUntolerated, wantMessage: wantGPUTaint,
		},
		{
			name: "first untolerated taint is named", node: taintedNode(gpuTaint, evict),
			tolerations: []corev1.Toleration{tolerateGPU},
			wantState:   NodeUntolerated, wantMessage: "taint maintenance:NoExecute is not tolerated",
		},
		{
			name: "NoExecute with tolerationSeconds is tolerated", node: taintedNode(evict),
			tolerations: []corev1.Toleration{{
				Key: "maintenance", Operator: corev1.TolerationOpExists, TolerationSeconds: new(int64(30)),
			}},
			wantState: NodeIncluded,
		},
		{
			name: "Gt toleration tolerates nothing", node: taintedNode(corev1.Taint{
				Key: "gpu-generation", Value: "8", Effect: corev1.TaintEffectNoSchedule,
			}),
			tolerations: []corev1.Toleration{{Key: "gpu-generation", Operator: corev1.TolerationOpGt, Value: "7"}},
			wantState:   NodeUntolerated, wantMessage: "taint gpu-generation=8:NoSchedule is not tolerated",
		},
		{
			name: "cordoned keeps Unschedulable", node: func() corev1.Node {
				n := taintedNode(corev1.Taint{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule})
				n.Spec.Unschedulable = true
				return n
			}(),
			wantState: NodeUnschedulable, wantMessage: msgCordoned,
		},
		{
			name: "not ready keeps NotReady", node: func() corev1.Node {
				n := withReady(taintedNode(corev1.Taint{
					Key: corev1.TaintNodeNotReady, Effect: corev1.TaintEffectNoExecute,
				}), corev1.ConditionFalse)
				return n
			}(),
			wantState: NodeNotReady, wantMessage: "Ready condition is False",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeClient{samples: map[string][]telemetry.Sample{tolerationNode: {sample(tolerationNode, "GPU-0")}}}
			b := &Builder{Telemetry: client, Now: fixedClock()}
			snap, err := b.Build(context.Background(), []corev1.Node{tt.node}, tt.tolerations)
			if err != nil {
				t.Fatal(err)
			}
			got := snap.Nodes[0]
			if got.State != tt.wantState || got.Message != tt.wantMessage {
				t.Fatalf("Node = %+v, want state %s, message %q", got, tt.wantState, tt.wantMessage)
			}
			if fetched := len(client.fetched) == 1; fetched != (tt.wantState == NodeIncluded) {
				t.Fatalf("fetched %v for state %s", client.fetched, got.State)
			}
		})
	}
}
