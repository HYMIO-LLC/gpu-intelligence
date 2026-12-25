/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// GPUPlacementRequestSpec asks for one GPU, and its Node, for a
// single-GPU workload.
//
// The spec cannot change after creation: a different request is a new
// object. The controller decides a request once; it never binds or
// creates Pods.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable; create a new request"
type GPUPlacementRequestSpec struct {
	// MemoryRequestMiB is the GPU memory the workload needs, in MiB.
	// It is required: 0 states explicitly that the workload has no
	// memory requirement, so free memory is not checked and nothing is
	// claimed.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1048576
	MemoryRequestMiB *int64 `json:"memoryRequestMiB"`

	// MaxTemperatureCelsius is the highest eligible GPU temperature.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=120
	// +kubebuilder:default=80
	// +optional
	MaxTemperatureCelsius *int32 `json:"maxTemperatureCelsius,omitempty"`

	// MaxUtilizationPercent is the highest eligible GPU utilization.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=90
	// +optional
	MaxUtilizationPercent *int32 `json:"maxUtilizationPercent,omitempty"`

	// MaxTelemetryAge is the oldest usable telemetry reading. It must
	// be longer than the controller's telemetry window; otherwise the
	// request is decided as InvalidRequest.
	//
	// +kubebuilder:default="2m"
	// +optional
	MaxTelemetryAge *metav1.Duration `json:"maxTelemetryAge,omitempty"`

	// ScoreTolerance is the number of whole score points below the best
	// score within which GPUs compete through the tie-break, so that
	// equally suitable GPUs share the load.
	//
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=0
	// +optional
	ScoreTolerance int32 `json:"scoreTolerance,omitempty"`

	// TieBreakKey identifies the workload for the tie-break, for
	// example a Pod UID or namespace/name. Requests with the same key
	// and the same telemetry get the same answer. Empty means the
	// request's own metadata.uid.
	//
	// +kubebuilder:validation:MaxLength=253
	// +optional
	TieBreakKey string `json:"tieBreakKey,omitempty"`

	// CurrentPlacement is the GPU the workload already uses. It is kept
	// while it is eligible and within ScoreTolerance of the best score;
	// it never makes an ineligible GPU eligible.
	//
	// +optional
	CurrentPlacement *GPUPlacement `json:"currentPlacement,omitempty"`

	// Tolerations of the workload. Nodes with a NoSchedule or NoExecute
	// taint that none of them tolerates are not considered. The Lt and
	// Gt operators are not supported: such a request is decided as
	// InvalidRequest.
	//
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// TTLSecondsAfterDecided is how long a decided request is kept
	// before the controller deletes it. Deleting a request releases its
	// memory claim.
	//
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=3600
	// +optional
	TTLSecondsAfterDecided *int32 `json:"ttlSecondsAfterDecided,omitempty"`
}

// GPUPlacement names one GPU on one Node.
type GPUPlacement struct {
	// NodeName is the Kubernetes Node name.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	NodeName string `json:"nodeName"`

	// GPUUUID is the GPU UUID as DCGM reports it.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +required
	GPUUUID string `json:"gpuUUID"`
}

// GPUMemoryClaim is memory promised to a decided request on one GPU.
// Later decisions subtract it from the GPU's free memory until
// ExpiresAt or until the request is deleted.
type GPUMemoryClaim struct {
	GPUPlacement `json:",inline"`

	// MemoryMiB is the request's MemoryRequestMiB.
	//
	// +kubebuilder:validation:Minimum=1
	// +required
	MemoryMiB int64 `json:"memoryMiB"`

	// ExpiresAt is the decision time plus the controller's claim TTL.
	//
	// +required
	ExpiresAt metav1.Time `json:"expiresAt"`
}

// GPUPlacementRequestStatus is the decision for the request.
//
// It records the result and the counts behind it, not the per-GPU
// ranking and rejections, which grow with the cluster and go to the
// controller's decision log line.
type GPUPlacementRequestStatus struct {
	// ObservedGeneration is the generation that was decided.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions hold the Decided condition. Decided=True is final: the
	// request is never decided again.
	//
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// DecidedAt is the time the telemetry snapshot was taken, which is
	// the time the decision refers to.
	//
	// +optional
	DecidedAt *metav1.Time `json:"decidedAt,omitempty"`

	// SelectedNode is the recommended Node; empty without a selection.
	//
	// +optional
	SelectedNode string `json:"selectedNode,omitempty"`

	// SelectedGPU is the recommended GPU UUID; empty without a
	// selection.
	//
	// +optional
	SelectedGPU string `json:"selectedGPU,omitempty"`

	// Score is the selected GPU's score (0–100) with three decimals,
	// for example "85.300".
	//
	// +optional
	Score string `json:"score,omitempty"`

	// CurrentKept is true when CurrentPlacement was given and selected.
	//
	// +optional
	CurrentKept bool `json:"currentKept,omitempty"`

	// NoSelectionCause is NoCandidates, TelemetryUnavailable,
	// LimitsExceeded or Mixed when nothing was selected.
	//
	// +optional
	NoSelectionCause string `json:"noSelectionCause,omitempty"`

	// Summary is one sentence explaining the decision.
	//
	// +optional
	Summary string `json:"summary,omitempty"`

	// Reasons counts rejected GPUs by rejection reason.
	//
	// +optional
	Reasons map[string]int32 `json:"reasons,omitempty"`

	// NodeStates counts Nodes by snapshot state, for example Included
	// or Untolerated.
	//
	// +optional
	NodeStates map[string]int32 `json:"nodeStates,omitempty"`

	// Claim is the memory claimed for this request. It is set only when
	// a GPU was selected and MemoryRequestMiB is above 0.
	//
	// +optional
	Claim *GPUMemoryClaim `json:"claim,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=gpr
// +kubebuilder:printcolumn:name="Decided",type=string,JSONPath=`.status.conditions[?(@.type=="Decided")].reason`
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.status.selectedNode`
// +kubebuilder:printcolumn:name="GPU",type=string,JSONPath=`.status.selectedGPU`
// +kubebuilder:printcolumn:name="Score",type=string,JSONPath=`.status.score`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// GPUPlacementRequest asks the GPU scheduling subsystem to recommend
// one GPU for a workload. The recommendation and its memory claim are
// in status; nothing is bound.
type GPUPlacementRequest struct {
	metav1.TypeMeta `json:",inline"`

	// Metadata contains standard Kubernetes resource metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// Spec is the request.
	// +required
	Spec GPUPlacementRequestSpec `json:"spec"`

	// Status is the decision.
	// +optional
	Status GPUPlacementRequestStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// GPUPlacementRequestList contains a list of GPUPlacementRequest
// resources.
type GPUPlacementRequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GPUPlacementRequest `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(
			SchemeGroupVersion,
			&GPUPlacementRequest{},
			&GPUPlacementRequestList{},
		)
		return nil
	})
}
