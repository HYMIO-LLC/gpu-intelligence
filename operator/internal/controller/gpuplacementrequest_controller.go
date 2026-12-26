package controller

import (
	"context"
	"errors"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"

	gpuv1alpha1 "github.com/HYMIO-LLC/gpu-intelligence/operator/api/v1alpha1"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/claims"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/snapshot"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/util/retry"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// Defaults of GPUPlacementRequestReconciler.
const (
	// DefaultClaimTTL is how long a decision's memory claim holds.
	DefaultClaimTTL = 10 * time.Minute
	// DefaultPlacementTelemetryWindow is the smoothing window of the
	// placement controller's telemetry client.
	DefaultPlacementTelemetryWindow = time.Minute
	// DefaultDecisionTimeout bounds the Node list, every telemetry fetch
	// and the ledger list of one decision.
	DefaultDecisionTimeout = time.Minute
)

// Decided condition of a GPUPlacementRequest.
const (
	ConditionDecided = "Decided"

	ReasonSelected       = "Selected"
	ReasonNoEligibleGPU  = "NoEligibleGPU"
	ReasonInvalidRequest = "InvalidRequest"
)

// errAlreadyDecided stops a status write when a fresh read shows that
// the request was decided or deleted meanwhile.
var errAlreadyDecided = errors.New("GPUPlacementRequest already decided")

// GPUPlacementRequestReconciler decides each GPUPlacementRequest once
// and records the decision, and the memory it claims, in the request's
// status.
//
// It runs on the leader only, one request at a time, and holds no
// claims in memory: every decision lists all requests through
// APIReader, an uncached reader, so a claim written by the previous
// decision is always seen. It never binds or creates Pods and never
// writes Nodes.
type GPUPlacementRequestReconciler struct {
	client.Client

	// APIReader reads requests without the cache. Required.
	APIReader client.Reader

	// Telemetry is the smoothed telemetry client. Required.
	Telemetry telemetry.Client

	// TelemetryWindow is the Telemetry client's window; a request's
	// maxTelemetryAge must be longer.
	TelemetryWindow time.Duration

	// Engine decides; nil means scheduling.NewEngine().
	Engine scheduling.Engine

	// Metrics records decisions; nil records nothing.
	Metrics *explain.SchedulingMetrics

	// ClaimTTL is how long a claim holds; zero means DefaultClaimTTL.
	ClaimTTL time.Duration

	// Timeout bounds one decision; zero means DefaultDecisionTimeout.
	Timeout time.Duration

	// Now returns the current time. Nil means time.Now.
	Now func() time.Time

	// mu serializes decisions from the ledger list to the status write.
	mu sync.Mutex
}

// +kubebuilder:rbac:groups=gpu.hymio.dev,resources=gpuplacementrequests,verbs=get;list;watch;update;patch;delete
// +kubebuilder:rbac:groups=gpu.hymio.dev,resources=gpuplacementrequests/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch

// Reconcile decides an undecided request, or deletes a decided one
// whose ttlSecondsAfterDecided has passed.
//
// Telemetry failures are decisions (NoEligibleGPU, cause
// TelemetryUnavailable), not errors. An error is returned only when
// the Node list, the snapshot, the ledger list or the status write
// fails; then nothing is written and nothing is claimed.
func (r *GPUPlacementRequestReconciler) Reconcile(
	ctx context.Context,
	req ctrl.Request,
) (ctrl.Result, error) {
	gpr := &gpuv1alpha1.GPUPlacementRequest{}
	if err := r.Get(ctx, req.NamespacedName, gpr); err != nil {
		// A deleted request takes its claim with it.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !gpr.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if isDecided(gpr) {
		return r.expire(ctx, gpr)
	}

	decidedAt, err := r.decide(ctx, gpr)
	if errors.Is(err, errAlreadyDecided) {
		// Another reconcile decided it; read the fresh status later.
		return ctrl.Result{RequeueAfter: minRequeue}, nil
	}
	if err != nil {
		logf.FromContext(ctx).Error(err, "Failed to decide GPUPlacementRequest",
			"name", req.Name, "namespace", req.Namespace)
		return ctrl.Result{}, err
	}
	// Status-only updates are filtered out, so schedule the TTL
	// deletion now.
	return ctrl.Result{RequeueAfter: max(r.remainingTTL(gpr, decidedAt), minRequeue)}, nil
}

// minRequeue is the shortest requeue after a decision.
const minRequeue = time.Second

// defaultTTLAfterDecided is the API default of ttlSecondsAfterDecided,
// used when the field is unset (the API server always sets it).
const defaultTTLAfterDecided = time.Hour

// remainingTTL is the time until a request decided at decidedAt may be
// deleted.
func (r *GPUPlacementRequestReconciler) remainingTTL(
	gpr *gpuv1alpha1.GPUPlacementRequest,
	decidedAt time.Time,
) time.Duration {
	ttl := defaultTTLAfterDecided
	if s := gpr.Spec.TTLSecondsAfterDecided; s != nil {
		ttl = time.Duration(*s) * time.Second
	}
	return decidedAt.Add(ttl).Sub(r.now())
}

// isDecided reports whether the request has a final Decided condition.
func isDecided(gpr *gpuv1alpha1.GPUPlacementRequest) bool {
	return meta.IsStatusConditionTrue(gpr.Status.Conditions, ConditionDecided)
}

// expire deletes a decided request after its TTL, or requeues until
// then.
func (r *GPUPlacementRequestReconciler) expire(
	ctx context.Context,
	gpr *gpuv1alpha1.GPUPlacementRequest,
) (ctrl.Result, error) {
	if gpr.Status.DecidedAt == nil {
		return ctrl.Result{}, nil
	}
	if remaining := r.remainingTTL(gpr, gpr.Status.DecidedAt.Time); remaining > 0 {
		return ctrl.Result{RequeueAfter: remaining}, nil
	}
	if err := r.Delete(ctx, gpr, client.Preconditions{UID: &gpr.UID}); client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("Deleted decided GPUPlacementRequest after its TTL",
		"name", gpr.Name, "namespace", gpr.Namespace)
	return ctrl.Result{}, nil
}

// decide runs one decision under the mutex, writes it and returns its
// time.
func (r *GPUPlacementRequestReconciler) decide(
	ctx context.Context,
	gpr *gpuv1alpha1.GPUPlacementRequest,
) (time.Time, error) {
	request, err := r.schedulingRequest(gpr)
	if err != nil {
		status := invalidStatus(gpr, err, r.now())
		return status.DecidedAt.Time, r.writeStatus(ctx, gpr, status)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()

	nodes := &corev1.NodeList{}
	if err := r.List(ctx, nodes); err != nil {
		return time.Time{}, err
	}
	snap, err := (&snapshot.Builder{Telemetry: r.Telemetry, Now: r.Now}).
		Build(ctx, nodes.Items, gpr.Spec.Tolerations)
	if err != nil {
		return time.Time{}, err
	}

	ledger := &gpuv1alpha1.GPUPlacementRequestList{}
	if err := r.APIReader.List(ctx, ledger); err != nil {
		return time.Time{}, err
	}
	active, err := activeClaims(ledger, gpr)
	if err != nil {
		return time.Time{}, err
	}
	candidates := claims.Apply(snap.Candidates, active, snap.TakenAt)

	report, err := explain.Explain(candidates, request, snap.TakenAt, r.engine())
	if err != nil {
		return time.Time{}, err
	}
	report = explain.WithFailedFetches(report,
		snap.StateCounts()[snapshot.NodeTelemetryFailed], len(snap.Nodes))

	status := decidedStatus(gpr, report, snap, r.claimTTL())
	if err := r.writeStatus(ctx, gpr, status); err != nil {
		return time.Time{}, err
	}

	r.Metrics.Observe(report, time.Since(started))
	logf.FromContext(ctx).Info(explain.DecisionLogMessage,
		append(report.LogValues(), "name", gpr.Name, "namespace", gpr.Namespace)...)
	return snap.TakenAt, nil
}

// activeClaims returns the claims in the ledger, except this request's
// own. It fails when the request itself is gone or already decided, so
// a request whose cached copy is stale is never decided twice.
func activeClaims(
	ledger *gpuv1alpha1.GPUPlacementRequestList,
	self *gpuv1alpha1.GPUPlacementRequest,
) ([]claims.Claim, error) {
	var out []claims.Claim
	found := false
	for i := range ledger.Items {
		item := &ledger.Items[i]
		if item.UID == self.UID {
			found = true
			if isDecided(item) {
				return nil, errAlreadyDecided
			}
			continue
		}
		if c := item.Status.Claim; c != nil {
			out = append(out, claims.Claim{
				NodeName:  c.NodeName,
				GPUUUID:   c.GPUUUID,
				MemoryMiB: c.MemoryMiB,
				ExpiresAt: c.ExpiresAt.Time,
			})
		}
	}
	if !found {
		return nil, errAlreadyDecided
	}
	return out, nil
}

// writeStatus writes status on a fresh copy of the request with an
// optimistic lock. It stops with errAlreadyDecided when the fresh copy
// is decided or gone.
func (r *GPUPlacementRequestReconciler) writeStatus(
	ctx context.Context,
	gpr *gpuv1alpha1.GPUPlacementRequest,
	status gpuv1alpha1.GPUPlacementRequestStatus,
) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &gpuv1alpha1.GPUPlacementRequest{}
		if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(gpr), latest); err != nil {
			if apierrors.IsNotFound(err) {
				return errAlreadyDecided
			}
			return err
		}
		if latest.UID != gpr.UID || isDecided(latest) {
			return errAlreadyDecided
		}
		original := latest.DeepCopy()
		latest.Status = status
		return r.Status().Patch(ctx, latest,
			client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{}))
	})
}

// SetupWithManager registers the controller. It reconciles one request
// at a time and ignores status-only updates.
func (r *GPUPlacementRequestReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil || r.Telemetry == nil {
		return errors.New("GPUPlacementRequest controller needs an APIReader and a telemetry client")
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&gpuv1alpha1.GPUPlacementRequest{},
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Named("gpuplacementrequest").
		Complete(r)
}

func (r *GPUPlacementRequestReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *GPUPlacementRequestReconciler) engine() scheduling.Engine {
	if r.Engine != nil {
		return r.Engine
	}
	return scheduling.NewEngine()
}

func (r *GPUPlacementRequestReconciler) claimTTL() time.Duration {
	if r.ClaimTTL > 0 {
		return r.ClaimTTL
	}
	return DefaultClaimTTL
}

func (r *GPUPlacementRequestReconciler) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return DefaultDecisionTimeout
}
