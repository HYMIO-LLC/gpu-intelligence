package controller

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Values shared by the GPUHealthPolicy tests.
const (
	testNamespace                 = metav1.NamespaceDefault
	testGroup                     = "gpu.hymio.dev"
	testAction                    = "AlertOnly"
	testNodeName                  = "gpu-node-1"
	gpuTestName                   = "gpu-test"
	enabledValue                  = "enabled"
	acceleratorLabel              = "accelerator"
	nvidiaAccelerator             = "nvidia"
	testGPUUUID                   = "GPU-001"
	nodeOne                       = "node-1"
	nodeTwo                       = "node-2"
	reasonIncompleteNodeTelemetry = "IncompleteNodeTelemetry"
)
