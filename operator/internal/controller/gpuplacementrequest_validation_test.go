package controller

import (
	"context"
	"time"

	gpuv1alpha1 "github.com/HYMIO-LLC/gpu-intelligence/operator/api/v1alpha1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/uuid"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Placement used by the validation specs.
const (
	validationNode = "node-a"
	validationGPU  = "GPU-0"
)

var _ = Describe("GPUPlacementRequest CRD Validation", func() {
	var (
		testCtx context.Context
		created []client.Object
	)

	newRequest := func(memoryMiB int64) *gpuv1alpha1.GPUPlacementRequest {
		return &gpuv1alpha1.GPUPlacementRequest{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: metav1.NamespaceDefault,
				Name:      "gpr-" + string(uuid.NewUUID()),
			},
			Spec: gpuv1alpha1.GPUPlacementRequestSpec{MemoryRequestMiB: &memoryMiB},
		}
	}
	create := func(obj client.Object) error {
		err := k8sClient.Create(testCtx, obj)
		if err == nil {
			created = append(created, obj)
		}
		return err
	}

	BeforeEach(func() {
		testCtx = context.Background()
		created = nil
	})

	AfterEach(func() {
		for _, obj := range created {
			Expect(client.IgnoreNotFound(k8sClient.Delete(testCtx, obj))).To(Succeed())
		}
	})

	It("applies the defaults", func() {
		req := newRequest(0)
		Expect(create(req)).To(Succeed())

		got := &gpuv1alpha1.GPUPlacementRequest{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(req), got)).To(Succeed())
		Expect(*got.Spec.MemoryRequestMiB).To(BeZero())
		Expect(*got.Spec.MaxTemperatureCelsius).To(Equal(int32(80)))
		Expect(*got.Spec.MaxUtilizationPercent).To(Equal(int32(90)))
		Expect(got.Spec.MaxTelemetryAge.Duration).To(Equal(2 * time.Minute))
		Expect(*got.Spec.TTLSecondsAfterDecided).To(Equal(int32(3600)))
		Expect(got.Spec.ScoreTolerance).To(BeZero())
		Expect(got.Spec.TieBreakKey).To(BeEmpty())
	})

	It("rejects a request without memoryRequestMiB", func() {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "gpu.hymio.dev/v1alpha1",
			"kind":       "GPUPlacementRequest",
			"metadata": map[string]any{
				"namespace": metav1.NamespaceDefault,
				"name":      "gpr-" + string(uuid.NewUUID()),
			},
			"spec": map[string]any{"maxTemperatureCelsius": int64(80)},
		}}
		err := create(obj)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "error: %v", err)
		Expect(err.Error()).To(ContainSubstring("memoryRequestMiB"))
	})

	DescribeTable("rejects out-of-range fields",
		func(mutate func(*gpuv1alpha1.GPUPlacementRequestSpec), field string) {
			req := newRequest(8192)
			mutate(&req.Spec)
			err := create(req)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "error: %v", err)
			Expect(err.Error()).To(ContainSubstring(field))
		},
		Entry("negative memory", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MemoryRequestMiB = new(int64(-1))
		}, "memoryRequestMiB"),
		Entry("memory above 1 TiB", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MemoryRequestMiB = new(int64(1<<20 + 1))
		}, "memoryRequestMiB"),
		Entry("temperature 0", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MaxTemperatureCelsius = new(int32(0))
		}, "maxTemperatureCelsius"),
		Entry("temperature 121", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MaxTemperatureCelsius = new(int32(121))
		}, "maxTemperatureCelsius"),
		Entry("utilization 101", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.MaxUtilizationPercent = new(int32(101))
		}, "maxUtilizationPercent"),
		Entry("tolerance 101", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.ScoreTolerance = 101
		}, "scoreTolerance"),
		Entry("negative TTL", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.TTLSecondsAfterDecided = new(int32(-1))
		}, "ttlSecondsAfterDecided"),
		Entry("placement without GPU", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.CurrentPlacement = &gpuv1alpha1.GPUPlacement{NodeName: validationNode}
		}, "gpuUUID"),
		Entry("33 tolerations", func(s *gpuv1alpha1.GPUPlacementRequestSpec) {
			s.Tolerations = make([]corev1.Toleration, 33)
			for i := range s.Tolerations {
				s.Tolerations[i] = corev1.Toleration{Operator: corev1.TolerationOpExists}
			}
		}, "tolerations"),
	)

	It("keeps the spec immutable but lets the status change", func() {
		req := newRequest(8192)
		req.Spec.CurrentPlacement = &gpuv1alpha1.GPUPlacement{NodeName: validationNode, GPUUUID: validationGPU}
		Expect(create(req)).To(Succeed())

		changed := req.DeepCopy()
		changed.Spec.MemoryRequestMiB = new(int64(4096))
		err := k8sClient.Update(testCtx, changed)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "error: %v", err)
		Expect(err.Error()).To(ContainSubstring("spec is immutable"))

		decided := req.DeepCopy()
		decided.Status.SelectedNode = validationNode
		decided.Status.SelectedGPU = validationGPU
		decided.Status.Claim = &gpuv1alpha1.GPUMemoryClaim{
			GPUPlacement: gpuv1alpha1.GPUPlacement{NodeName: validationNode, GPUUUID: validationGPU},
			MemoryMiB:    8192,
			ExpiresAt:    metav1.NewTime(time.Date(2026, 10, 29, 12, 10, 0, 0, time.UTC)),
		}
		Expect(k8sClient.Status().Update(testCtx, decided)).To(Succeed())

		got := &gpuv1alpha1.GPUPlacementRequest{}
		Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(req), got)).To(Succeed())
		Expect(got.Status.Claim.MemoryMiB).To(Equal(int64(8192)))
		Expect(got.Status.Claim.NodeName).To(Equal(validationNode))
	})
})
