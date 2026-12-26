package controller

import (
	"context"
	"errors"
	"sync"
	"time"

	gpuv1alpha1 "github.com/HYMIO-LLC/gpu-intelligence/operator/api/v1alpha1"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/explain"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/scheduling"
	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// placementNow is the fixed clock of the placement specs.
var placementNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

// placementGPU is one GPU of a placement spec, as the fake telemetry
// reports it 15 s before placementNow.
type placementGPU struct {
	uuid    string
	temp    float64
	util    float64
	freeMiB float64
}

// lockedTelemetry is a fake telemetry client safe for concurrent
// reconciles.
type lockedTelemetry struct {
	mu   sync.Mutex
	data map[string][]telemetry.Sample
	err  error
}

func (f *lockedTelemetry) FetchNode(_ context.Context, nodeName string) ([]telemetry.Sample, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.data[nodeName], nil
}

func (f *lockedTelemetry) set(node string, gpus ...placementGPU) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := placementNow.Add(-15 * time.Second)
	samples := make([]telemetry.Sample, 0, len(gpus))
	for _, g := range gpus {
		samples = append(samples, telemetry.Sample{
			NodeName:           node,
			GPUUUID:            g.uuid,
			TemperatureCelsius: &telemetry.Reading{Value: g.temp, ObservedAt: at},
			UtilizationPercent: &telemetry.Reading{Value: g.util, ObservedAt: at},
			MemoryFreeMiB:      &telemetry.Reading{Value: g.freeMiB, ObservedAt: at},
		})
	}
	f.data[node] = samples
}

var _ = Describe("GPUPlacementRequest Controller", func() {
	var (
		testCtx context.Context
		testID  string
		fake    *lockedTelemetry
		clock   time.Time
		r       *GPUPlacementRequestReconciler
		reg     *prometheus.Registry
	)

	// createNode creates a Ready Node; taints are optional.
	createNode := func(suffix string, taints ...corev1.Taint) string {
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "gpr-" + suffix + "-" + testID},
			Spec:       corev1.NodeSpec{Taints: taints},
		}
		Expect(k8sClient.Create(testCtx, node)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(context.Background(), node))).To(Succeed())
		})
		node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
		Expect(k8sClient.Status().Update(testCtx, node)).To(Succeed())
		// The API server adds node.kubernetes.io/not-ready on creation
		// and envtest has no Node controller to remove it: set the
		// spec's taints explicitly.
		node.Spec.Taints = taints
		Expect(k8sClient.Update(testCtx, node)).To(Succeed())
		return node.Name
	}

	createRequest := func(memoryMiB int64, mutate ...func(*gpuv1alpha1.GPUPlacementRequestSpec)) *gpuv1alpha1.GPUPlacementRequest {
		gpr := &gpuv1alpha1.GPUPlacementRequest{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "gpr-", Namespace: metav1.NamespaceDefault},
			Spec:       gpuv1alpha1.GPUPlacementRequestSpec{MemoryRequestMiB: &memoryMiB},
		}
		for _, m := range mutate {
			m(&gpr.Spec)
		}
		Expect(k8sClient.Create(testCtx, gpr)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(context.Background(), gpr))).To(Succeed())
		})
		return gpr
	}

	reconcileRequest := func(gpr *gpuv1alpha1.GPUPlacementRequest) (reconcile.Result, error) {
		return r.Reconcile(testCtx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(gpr)})
	}

	decide := func(gpr *gpuv1alpha1.GPUPlacementRequest) *gpuv1alpha1.GPUPlacementRequest {
		_, err := reconcileRequest(gpr)
		Expect(err).NotTo(HaveOccurred())
		got := &gpuv1alpha1.GPUPlacementRequest{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(gpr), got)).To(Succeed())
		return got
	}

	decidedReason := func(gpr *gpuv1alpha1.GPUPlacementRequest) string {
		c := meta.FindStatusCondition(gpr.Status.Conditions, ConditionDecided)
		Expect(c).NotTo(BeNil())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		return c.Reason
	}

	BeforeEach(func() {
		testCtx = context.Background()
		testID = string(uuid.NewUUID())[:8]
		fake = &lockedTelemetry{data: map[string][]telemetry.Sample{}}
		clock = placementNow
		reg = prometheus.NewRegistry()
		r = &GPUPlacementRequestReconciler{
			Client:          k8sClient,
			APIReader:       k8sClient,
			Telemetry:       fake,
			TelemetryWindow: time.Minute,
			Metrics:         explain.NewSchedulingMetrics(reg),
			Now:             func() time.Time { return clock },
		}
	})

	It("selects a GPU, claims its memory and decides only once", func() {
		node := createNode("a")
		gpu := "GPU-a-" + testID
		fake.set(node, placementGPU{uuid: gpu, temp: 40, util: 20, freeMiB: 24000})

		gpr := createRequest(8192)
		res, err := reconcileRequest(gpr)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(time.Hour), "TTL deletion scheduled")

		got := &gpuv1alpha1.GPUPlacementRequest{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(gpr), got)).To(Succeed())
		Expect(decidedReason(got)).To(Equal(ReasonSelected))
		Expect(got.Status.SelectedNode).To(Equal(node))
		Expect(got.Status.SelectedGPU).To(Equal(gpu))
		Expect(got.Status.Score).To(Equal("86.000"))
		Expect(got.Status.DecidedAt.Time.Equal(placementNow)).To(BeTrue())
		Expect(got.Status.NodeStates["Included"]).To(BeNumerically(">=", 1))
		Expect(got.Status.Claim).NotTo(BeNil())
		Expect(got.Status.Claim.NodeName).To(Equal(node))
		Expect(got.Status.Claim.GPUUUID).To(Equal(gpu))
		Expect(got.Status.Claim.MemoryMiB).To(Equal(int64(8192)))
		Expect(got.Status.Claim.ExpiresAt.Time.Equal(placementNow.Add(DefaultClaimTTL))).To(BeTrue())
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))

		By("not deciding again when telemetry changes")
		other := createNode("b")
		fake.set(other, placementGPU{uuid: "GPU-b-" + testID, temp: 40, util: 0, freeMiB: 80000})
		again := decide(gpr)
		Expect(again.Status.SelectedNode).To(Equal(node))
		Expect(again.ResourceVersion).To(Equal(got.ResourceVersion))
	})

	It("subtracts claims of earlier requests and releases them on deletion and expiry", func() {
		nodeA := createNode("a")
		nodeB := createNode("b")
		gpuA, gpuB := "GPU-a-"+testID, "GPU-b-"+testID
		fake.set(nodeA, placementGPU{uuid: gpuA, temp: 40, util: 10, freeMiB: 24000}) // 93
		fake.set(nodeB, placementGPU{uuid: gpuB, temp: 40, util: 30, freeMiB: 20000}) // 79

		first := decide(createRequest(16000))
		Expect(first.Status.SelectedGPU).To(Equal(gpuA))

		second := decide(createRequest(16000))
		Expect(second.Status.SelectedGPU).To(Equal(gpuB), "GPU A has 8000 MiB left after the first claim")

		third := decide(createRequest(16000))
		Expect(decidedReason(third)).To(Equal(ReasonNoEligibleGPU))
		Expect(third.Status.Reasons[scheduling.ReasonInsufficientMemory]).To(BeNumerically(">=", 2))
		Expect(third.Status.Claim).To(BeNil())

		By("releasing the first claim when its request is deleted")
		Expect(k8sClient.Delete(testCtx, first)).To(Succeed())
		fourth := decide(createRequest(16000))
		Expect(fourth.Status.SelectedGPU).To(Equal(gpuA))

		By("ignoring claims at their expiry")
		clock = placementNow.Add(DefaultClaimTTL)
		fake.set(nodeA, placementGPU{uuid: gpuA, temp: 40, util: 10, freeMiB: 24000})
		r.Now = func() time.Time { return clock }
		// Readings are now 10 min old: allow them for this step.
		fifth := decide(createRequest(16000, func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MaxTelemetryAge = &metav1.Duration{Duration: time.Hour}
		}))
		Expect(fifth.Status.SelectedGPU).To(Equal(gpuA))
	})

	It("claims nothing for memoryRequestMiB 0", func() {
		node := createNode("a")
		fake.set(node, placementGPU{uuid: "GPU-a-" + testID, temp: 40, util: 20, freeMiB: 100})
		got := decide(createRequest(0))
		Expect(decidedReason(got)).To(Equal(ReasonSelected))
		Expect(got.Status.Claim).To(BeNil())
	})

	It("keeps the current placement inside the top group", func() {
		nodeA := createNode("a")
		nodeB := createNode("b")
		fake.set(nodeA, placementGPU{uuid: "GPU-a-" + testID, temp: 40, util: 20, freeMiB: 24000}) // 86
		fake.set(nodeB, placementGPU{uuid: "GPU-b-" + testID, temp: 40, util: 21, freeMiB: 24000}) // 85.3
		got := decide(createRequest(1000, func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.ScoreTolerance = 1
			s.CurrentPlacement = &gpuv1alpha1.GPUPlacement{NodeName: nodeB, GPUUUID: "GPU-b-" + testID}
		}))
		Expect(got.Status.SelectedNode).To(Equal(nodeB))
		Expect(got.Status.CurrentKept).To(BeTrue())
	})

	It("skips Nodes whose taints the request does not tolerate", func() {
		taint := corev1.Taint{Key: "hymio.dev/gpu-" + testID, Effect: corev1.TaintEffectNoSchedule}
		node := createNode("t", taint)
		fake.set(node, placementGPU{uuid: "GPU-t-" + testID, temp: 40, util: 0, freeMiB: 24000})

		untolerated := decide(createRequest(1000))
		Expect(untolerated.Status.SelectedNode).NotTo(Equal(node))
		Expect(untolerated.Status.NodeStates["Untolerated"]).To(BeNumerically(">=", 1))

		tolerated := decide(createRequest(1000, func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.Tolerations = []corev1.Toleration{{Key: taint.Key, Operator: corev1.TolerationOpExists}}
		}))
		Expect(tolerated.Status.SelectedNode).To(Equal(node))
	})

	DescribeTable("decides invalid requests as InvalidRequest",
		func(mutate func(*gpuv1alpha1.GPUPlacementRequestSpec), wantMessage string) {
			got := decide(createRequest(1000, mutate))
			Expect(decidedReason(got)).To(Equal(ReasonInvalidRequest))
			Expect(meta.FindStatusCondition(got.Status.Conditions, ConditionDecided).Message).
				To(ContainSubstring(wantMessage))
			Expect(got.Status.DecidedAt).NotTo(BeNil())
			Expect(got.Status.Claim).To(BeNil())
		},
		Entry("Gt toleration", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.Tolerations = []corev1.Toleration{{Key: "gen", Operator: corev1.TolerationOpGt, Value: "7"}}
		}, "toleration 0 uses operator Gt"),
		Entry("telemetry age not above the window", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MaxTelemetryAge = &metav1.Duration{Duration: time.Minute}
		}, "must be longer than the telemetry window"),
		Entry("padded current placement", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.CurrentPlacement = &gpuv1alpha1.GPUPlacement{NodeName: " node-a", GPUUUID: "GPU-0"}
		}, "CurrentPlacement needs a Node name and a GPU UUID"),
	)

	It("records a telemetry outage as a decision, not an error", func() {
		createNode("a")
		fake.err = errors.New("Prometheus request failed: connection refused")
		got := decide(createRequest(1000))
		Expect(decidedReason(got)).To(Equal(ReasonNoEligibleGPU))
		Expect(got.Status.NoSelectionCause).To(Equal(explain.CauseTelemetryUnavailable))
		Expect(got.Status.Summary).To(ContainSubstring("the telemetry fetch failed"))
		Expect(got.Status.Claim).To(BeNil())
	})

	It("deletes a decided request after its TTL", func() {
		node := createNode("a")
		fake.set(node, placementGPU{uuid: "GPU-a-" + testID, temp: 40, util: 20, freeMiB: 24000})
		gpr := createRequest(1000, func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.TTLSecondsAfterDecided = new(int32(60))
		})
		decide(gpr)

		clock = placementNow.Add(59 * time.Second)
		res, err := reconcileRequest(gpr)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(time.Second))

		clock = placementNow.Add(60 * time.Second)
		_, err = reconcileRequest(gpr)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(testCtx, client.ObjectKeyFromObject(gpr), &gpuv1alpha1.GPUPlacementRequest{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "error: %v", err)

		By("ignoring a request that is gone")
		_, err = reconcileRequest(gpr)
		Expect(err).NotTo(HaveOccurred())
	})

	It("never claims more than a GPU's free memory under concurrent reconciles", func() {
		node := createNode("a")
		gpu := "GPU-a-" + testID
		fake.set(node, placementGPU{uuid: gpu, temp: 40, util: 20, freeMiB: 50000})

		requests := make([]*gpuv1alpha1.GPUPlacementRequest, 20)
		for i := range requests {
			requests[i] = createRequest(8000)
		}
		var wg sync.WaitGroup
		for _, gpr := range requests {
			wg.Go(func() {
				defer GinkgoRecover()
				_, err := reconcileRequest(gpr)
				Expect(err).NotTo(HaveOccurred())
			})
		}
		wg.Wait()

		var claimed int64
		var selected int
		for _, gpr := range requests {
			got := &gpuv1alpha1.GPUPlacementRequest{}
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(gpr), got)).To(Succeed())
			Expect(isDecided(got)).To(BeTrue())
			if c := got.Status.Claim; c != nil && c.GPUUUID == gpu {
				claimed += c.MemoryMiB
				selected++
			}
		}
		Expect(claimed).To(BeNumerically("<=", 50000))
		Expect(selected).To(Equal(6), "6 × 8000 MiB fit into 50000 MiB")

		By("recording one decision per request")
		families, err := reg.Gather()
		Expect(err).NotTo(HaveOccurred())
		var decisions float64
		for _, f := range families {
			if f.GetName() == "hymio_gpu_scheduling_decisions_total" {
				for _, m := range f.GetMetric() {
					decisions += m.GetCounter().GetValue()
				}
			}
		}
		Expect(decisions).To(Equal(float64(len(requests))))
	})
})
