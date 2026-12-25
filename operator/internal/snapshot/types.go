// Package snapshot turns a Kubernetes Node list and GPU telemetry into
// scheduling candidates observed at one fixed time.
//
// It is read-only: it never writes to Kubernetes, never lists Nodes
// itself and never decides placement. The caller lists Nodes and
// passes the result; the scheduling engine decides.
package snapshot

import (
	"time"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
)

// NodeState records what the snapshot did with one Node.
type NodeState string

// Node states. Only NodeIncluded contributes candidates. The other
// states are reasons a Node's GPUs are absent from the snapshot; none
// of them is an error of the snapshot as a whole.
const (
	// NodeIncluded means telemetry was fetched and returned at least one
	// GPU sample for the Node.
	NodeIncluded NodeState = "Included"
	// NodeNotReady means the Node's Ready condition is missing or not
	// True. Its telemetry is not fetched.
	NodeNotReady NodeState = "NotReady"
	// NodeUnschedulable means the Node is cordoned
	// (spec.unschedulable). Its telemetry is not fetched.
	NodeUnschedulable NodeState = "Unschedulable"
	// NodeTerminating means the Node has a deletion timestamp. Its
	// telemetry is not fetched.
	NodeTerminating NodeState = "Terminating"
	// NodeUntolerated means the Node has a NoSchedule or NoExecute
	// taint that the request does not tolerate. Its telemetry is not
	// fetched.
	NodeUntolerated NodeState = "Untolerated"
	// NodeTelemetryFailed means the telemetry fetch failed or returned
	// samples that do not belong to the Node. No sample from the Node
	// is used.
	NodeTelemetryFailed NodeState = "TelemetryFailed"
	// NodeNoGPUTelemetry means the fetch succeeded but returned no GPU
	// sample: a Node without GPUs, or without an exporter.
	NodeNoGPUTelemetry NodeState = "NoGPUTelemetry"
)

// NodeStatus explains one Node of the input list.
type NodeStatus struct {
	Name  string    `json:"name"`
	State NodeState `json:"state"`

	// GPUs is the number of samples taken from the Node. It is non-zero
	// only for NodeIncluded.
	GPUs int `json:"gpus"`

	// Message describes the state for people, for example the
	// telemetry error. It is empty for NodeIncluded.
	Message string `json:"message,omitempty"`
}

// Snapshot is a set of candidates and the time to evaluate them at.
//
// Candidates are not filtered: stale, invalid or conflicting samples
// are kept so that scheduling.Filter rejects them with a reason.
type Snapshot struct {
	// TakenAt is read after every telemetry fetch has returned. Pass it
	// as now to scheduling.Engine.Select, so that the decision and its
	// freshness checks refer to the same instant.
	TakenAt time.Time

	// Candidates are sorted by NodeName, then GPUUUID.
	Candidates []scheduling.Candidate

	// Nodes has one entry per input Node, sorted by name.
	Nodes []NodeStatus
}

// StateCounts returns the number of Nodes in each state. States
// without Nodes are absent.
func (s Snapshot) StateCounts() map[NodeState]int {
	counts := make(map[NodeState]int)
	for _, n := range s.Nodes {
		counts[n.State]++
	}
	return counts
}
