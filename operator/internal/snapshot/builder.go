package snapshot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// Messages for Nodes whose telemetry is not fetched or not usable.
const (
	msgTerminating   = "Node is being deleted"
	msgCordoned      = "Node is cordoned"
	msgNoGPUs        = "no GPU samples reported for this Node"
	msgReadyMissing  = "Ready condition is missing"
	msgFetchFailed   = "telemetry fetch failed: %v"
	msgForeignSample = "telemetry returned a sample for Node %q"
	msgUntolerated   = "taint %s is not tolerated"
)

// Builder builds snapshots from a Node list and a telemetry client.
// It keeps no state between calls and is safe for concurrent use when
// Telemetry is.
type Builder struct {
	// Telemetry is required.
	Telemetry telemetry.Client

	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
}

// NewBuilder returns a Builder that reads the wall clock.
func NewBuilder(client telemetry.Client) *Builder {
	return &Builder{Telemetry: client}
}

// Build fetches GPU telemetry for every Node that can receive new
// workloads and returns the samples as candidates.
//
// A Node is fetched only when it is Ready, not cordoned, not being
// deleted, and every NoSchedule or NoExecute taint on it is tolerated
// by one of tolerations, the workload's. PreferNoSchedule taints are
// soft and ignored, as is tolerationSeconds, as in the kube-scheduler
// TaintToleration filter. Lt and Gt tolerations tolerate nothing (fail
// closed). Nodes are fetched one at a time in name order; each fetch
// is bounded by the telemetry client's own timeout.
//
// Build fails closed per Node: a failed fetch, or a fetch returning a
// sample labelled with another Node, drops every sample of that Node
// and records NodeTelemetryFailed. It never invents a sample, and it
// keeps telemetry series labelled with Nodes outside the list out of
// the snapshot, because only listed Nodes are fetched.
//
// An error is returned only for unusable input (no client, an empty
// or padded Node name, a Node listed twice) or when ctx ends before
// all fetches finish. The input slice is not modified.
func (b *Builder) Build(
	ctx context.Context,
	nodes []corev1.Node,
	tolerations []corev1.Toleration,
) (Snapshot, error) {
	if b.Telemetry == nil {
		return Snapshot{}, errors.New("telemetry client is required")
	}

	sorted, err := sortedNodes(nodes)
	if err != nil {
		return Snapshot{}, err
	}

	var snap Snapshot
	for _, node := range sorted {
		status, samples := b.observe(ctx, node, tolerations)
		snap.Nodes = append(snap.Nodes, status)
		for _, s := range samples {
			snap.Candidates = append(snap.Candidates, scheduling.Candidate{Sample: s})
		}
	}

	if err := ctx.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot interrupted: %w", err)
	}

	// Read the clock after the last fetch: Prometheus timestamps may be
	// later than the start of the fetches.
	snap.TakenAt = b.now()

	slices.SortStableFunc(snap.Candidates, func(a, c scheduling.Candidate) int {
		return cmp.Or(
			cmp.Compare(a.Sample.NodeName, c.Sample.NodeName),
			cmp.Compare(a.Sample.GPUUUID, c.Sample.GPUUUID),
		)
	})
	return snap, nil
}

// observe classifies one Node and fetches its telemetry when the Node
// can receive workloads.
func (b *Builder) observe(
	ctx context.Context,
	node corev1.Node,
	tolerations []corev1.Toleration,
) (NodeStatus, []telemetry.Sample) {
	status := NodeStatus{Name: node.Name}

	state, message := schedulability(node)
	if state == "" {
		state, message = toleration(node, tolerations)
	}
	if state != "" {
		status.State = state
		status.Message = message
		return status, nil
	}

	samples, err := b.Telemetry.FetchNode(ctx, node.Name)
	if err != nil {
		status.State = NodeTelemetryFailed
		status.Message = fmt.Sprintf(msgFetchFailed, err)
		return status, nil
	}

	for _, s := range samples {
		if s.NodeName != node.Name {
			status.State = NodeTelemetryFailed
			status.Message = fmt.Sprintf(msgForeignSample, s.NodeName)
			return status, nil
		}
	}

	if len(samples) == 0 {
		status.State = NodeNoGPUTelemetry
		status.Message = msgNoGPUs
		return status, nil
	}

	status.State = NodeIncluded
	status.GPUs = len(samples)
	return status, slices.Clone(samples)
}

// schedulability returns a non-included state when the Node cannot
// receive new workloads, or "" when its telemetry should be fetched.
// The first matching rule wins: Terminating, Unschedulable, NotReady.
func schedulability(node corev1.Node) (NodeState, string) {
	if node.DeletionTimestamp != nil {
		return NodeTerminating, msgTerminating
	}
	if node.Spec.Unschedulable {
		return NodeUnschedulable, msgCordoned
	}

	for _, c := range node.Status.Conditions {
		if c.Type != corev1.NodeReady {
			continue
		}
		if c.Status == corev1.ConditionTrue {
			return "", ""
		}
		return NodeNotReady, fmt.Sprintf("Ready condition is %s", c.Status)
	}
	return NodeNotReady, msgReadyMissing
}

// toleration returns NodeUntolerated when the Node has a NoSchedule or
// NoExecute taint that no toleration tolerates, naming the first such
// taint in the Node's order, or "" otherwise. It runs after
// schedulability, because cordoned and not-ready Nodes carry automatic
// taints and keep their own states.
func toleration(node corev1.Node, tolerations []corev1.Toleration) (NodeState, string) {
	for _, taint := range node.Spec.Taints {
		if taint.Effect != corev1.TaintEffectNoSchedule && taint.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		tolerated := slices.ContainsFunc(tolerations, func(t corev1.Toleration) bool {
			// Comparison operators (Lt, Gt) are disabled: such a
			// toleration matches nothing.
			return t.ToleratesTaint(logr.Discard(), &taint, false)
		})
		if !tolerated {
			return NodeUntolerated, fmt.Sprintf(msgUntolerated, taint.ToString())
		}
	}
	return "", ""
}

// sortedNodes validates Node names and returns a copy sorted by name.
func sortedNodes(nodes []corev1.Node) ([]corev1.Node, error) {
	seen := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		if n.Name == "" || strings.TrimSpace(n.Name) != n.Name {
			return nil, fmt.Errorf("invalid Node name: %q", n.Name)
		}
		if _, ok := seen[n.Name]; ok {
			return nil, fmt.Errorf("duplicate Node name: %s", n.Name)
		}
		seen[n.Name] = struct{}{}
	}

	sorted := slices.Clone(nodes)
	slices.SortFunc(sorted, func(a, c corev1.Node) int {
		return cmp.Compare(a.Name, c.Name)
	})
	return sorted, nil
}

func (b *Builder) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}
