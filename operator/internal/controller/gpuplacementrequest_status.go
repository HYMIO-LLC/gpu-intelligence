package controller

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"

	gpuv1alpha1 "github.com/HYMIO-LLC/gpu-intelligence/operator/api/v1alpha1"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/snapshot"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// schedulingRequest builds the engine request from the spec. Every
// error wraps scheduling.ErrInvalidRequest and is decided as
// InvalidRequest.
func (r *GPUPlacementRequestReconciler) schedulingRequest(
	gpr *gpuv1alpha1.GPUPlacementRequest,
) (scheduling.Request, error) {
	spec := gpr.Spec
	for i, t := range spec.Tolerations {
		if t.Operator != "" && t.Operator != corev1.TolerationOpExists && t.Operator != corev1.TolerationOpEqual {
			return scheduling.Request{}, fmt.Errorf(
				"%w: toleration %d uses operator %s; only Exists and Equal are supported",
				scheduling.ErrInvalidRequest, i, t.Operator)
		}
	}

	ps := scheduling.PlacementSpec{
		MemoryRequestMiB: spec.MemoryRequestMiB,
		ScoreTolerance:   float64(spec.ScoreTolerance),
		TieBreakKey:      spec.TieBreakKey,
	}
	if v := spec.MaxTemperatureCelsius; v != nil {
		ps.MaxTemperatureCelsius = new(float64(*v))
	}
	if v := spec.MaxUtilizationPercent; v != nil {
		ps.MaxUtilizationPercent = new(float64(*v))
	}
	if v := spec.MaxTelemetryAge; v != nil {
		ps.MaxTelemetryAge = v.Duration
	}
	if p := spec.CurrentPlacement; p != nil {
		ps.CurrentPlacement = scheduling.Placement{NodeName: p.NodeName, GPUUUID: p.GPUUUID}
	}

	req, err := ps.Request(string(gpr.UID))
	if err != nil {
		return scheduling.Request{}, err
	}
	if req.MaxTelemetryAge <= r.TelemetryWindow {
		return scheduling.Request{}, fmt.Errorf(
			"%w: maxTelemetryAge %v must be longer than the telemetry window %v",
			scheduling.ErrInvalidRequest, req.MaxTelemetryAge, r.TelemetryWindow)
	}
	return req, nil
}

// invalidStatus is the final status of a request that cannot be
// decided.
func invalidStatus(
	gpr *gpuv1alpha1.GPUPlacementRequest,
	err error,
	now time.Time,
) gpuv1alpha1.GPUPlacementRequestStatus {
	status := gpuv1alpha1.GPUPlacementRequestStatus{
		ObservedGeneration: gpr.Generation,
		DecidedAt:          &metav1.Time{Time: now},
		Summary:            "Invalid request: " + err.Error(),
	}
	meta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type:               ConditionDecided,
		Status:             metav1.ConditionTrue,
		Reason:             ReasonInvalidRequest,
		Message:            err.Error(),
		ObservedGeneration: gpr.Generation,
	})
	return status
}

// decidedStatus is the final status of an explained decision. The
// claim is set only when a GPU was selected and memory was requested.
func decidedStatus(
	gpr *gpuv1alpha1.GPUPlacementRequest,
	report explain.Report,
	snap snapshot.Snapshot,
	claimTTL time.Duration,
) gpuv1alpha1.GPUPlacementRequestStatus {
	status := gpuv1alpha1.GPUPlacementRequestStatus{
		ObservedGeneration: gpr.Generation,
		DecidedAt:          &metav1.Time{Time: snap.TakenAt},
		NoSelectionCause:   report.NoSelectionCause,
		Summary:            report.Summary,
	}
	if len(report.Reasons) > 0 {
		status.Reasons = make(map[string]int32, len(report.Reasons))
		for reason, n := range report.Reasons {
			status.Reasons[reason] = int32(n)
		}
	}
	if counts := snap.StateCounts(); len(counts) > 0 {
		status.NodeStates = make(map[string]int32, len(counts))
		for state, n := range counts {
			status.NodeStates[string(state)] = int32(n)
		}
	}

	condition := metav1.Condition{
		Type:               ConditionDecided,
		Status:             metav1.ConditionTrue,
		Reason:             ReasonNoEligibleGPU,
		Message:            report.Summary,
		ObservedGeneration: gpr.Generation,
	}
	if sel := report.Selected; sel != nil {
		condition.Reason = ReasonSelected
		status.SelectedNode = sel.NodeName
		status.SelectedGPU = sel.GPUUUID
		status.Score = fmt.Sprintf("%.3f", sel.Score)
		status.CurrentKept = gpr.Spec.CurrentPlacement != nil && sel.Current
		if memory := *gpr.Spec.MemoryRequestMiB; memory > 0 {
			status.Claim = &gpuv1alpha1.GPUMemoryClaim{
				GPUPlacement: gpuv1alpha1.GPUPlacement{NodeName: sel.NodeName, GPUUUID: sel.GPUUUID},
				MemoryMiB:    memory,
				ExpiresAt:    metav1.Time{Time: snap.TakenAt.Add(claimTTL)},
			}
		}
	}
	meta.SetStatusCondition(&status.Conditions, condition)
	return status
}
