package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetricsEndpoint(t *testing.T) {
	handler := metricsHandler(gpuMetrics{
		Node: "gpu-node-1", UUID: "GPU-test-001",
		Temperature: 68, Utilization: 72, MemoryMiB: 4096,
	})

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	body := rec.Body.String()
	required := []string{
		`DCGM_FI_DEV_GPU_TEMP{node="gpu-node-1",UUID="GPU-test-001"} 68`,
		`DCGM_FI_DEV_GPU_UTIL{node="gpu-node-1",UUID="GPU-test-001"} 72`,
		`DCGM_FI_DEV_FB_USED{node="gpu-node-1",UUID="GPU-test-001"} 4096`,
	}
	for _, expected := range required {
		if !strings.Contains(body, expected) {
			t.Errorf("missing metric: %s", expected)
		}
	}
}

func TestMetricsEndpointMemoryCapacity(t *testing.T) {
	base := gpuMetrics{
		Node: "gpu-node-1", UUID: "GPU-test-001",
		Temperature: 68, Utilization: 72, MemoryMiB: 4096,
		MemoryFreeMiB: 19968, MemoryReservedMiB: 512,
	}
	existing := []string{
		`DCGM_FI_DEV_GPU_TEMP{node="gpu-node-1",UUID="GPU-test-001"} 68`,
		`DCGM_FI_DEV_GPU_UTIL{node="gpu-node-1",UUID="GPU-test-001"} 72`,
		`DCGM_FI_DEV_FB_USED{node="gpu-node-1",UUID="GPU-test-001"} 4096`,
	}
	capacity := []string{
		`DCGM_FI_DEV_FB_FREE{node="gpu-node-1",UUID="GPU-test-001"} 19968`,
		`DCGM_FI_DEV_FB_RESERVED{node="gpu-node-1",UUID="GPU-test-001"} 512`,
		"# TYPE DCGM_FI_DEV_FB_FREE gauge",
		"# TYPE DCGM_FI_DEV_FB_RESERVED gauge",
	}

	tests := []struct {
		name         string
		omit         bool
		wantCapacity bool
	}{
		{name: "default serves free and reserved", wantCapacity: true},
		{name: "omit removes free and reserved", omit: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := base
			m.OmitMemoryCapacity = tt.omit

			rec := httptest.NewRecorder()
			metricsHandler(m).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			body := rec.Body.String()

			for _, want := range existing {
				if !strings.Contains(body, want) {
					t.Errorf("missing existing metric: %s", want)
				}
			}
			for _, line := range capacity {
				if got := strings.Contains(body, line); got != tt.wantCapacity {
					t.Errorf("contains %q = %v, want %v", line, got, tt.wantCapacity)
				}
			}
			if !tt.wantCapacity &&
				(strings.Contains(body, "DCGM_FI_DEV_FB_FREE") ||
					strings.Contains(body, "DCGM_FI_DEV_FB_RESERVED")) {
				t.Errorf("omitted series still present:\n%s", body)
			}
		})
	}
}

func TestParseOmitMemoryCapacity(t *testing.T) {
	tests := []struct {
		value    string
		wantOmit bool
		wantErr  bool
	}{
		{value: "", wantOmit: false},
		{value: "false", wantOmit: false},
		{value: "0", wantOmit: false},
		{value: "true", wantOmit: true},
		{value: "1", wantOmit: true},
		{value: "yes", wantErr: true},
		{value: "ture", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			got, err := parseOmitMemoryCapacity(tt.value)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseOmitMemoryCapacity(%q) error = %v, wantErr = %v",
					tt.value, err, tt.wantErr)
			}
			if got != tt.wantOmit {
				t.Fatalf("parseOmitMemoryCapacity(%q) = %v, want %v",
					tt.value, got, tt.wantOmit)
			}
		})
	}
}

func TestHealthEndpoint(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	metricsHandler(gpuMetrics{}).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
}

func TestMetricLabelEscaping(t *testing.T) {
	actual := escapeLabel("gpu\"node\\test\n")
	expected := `gpu\"node\\test\n`
	if actual != expected {
		t.Fatalf("escaped label = %q, want %q", actual, expected)
	}
}

// failingWriter accepts n writes and fails every later one.
type failingWriter struct {
	header http.Header
	n      int
	writes int
}

func (f *failingWriter) Header() http.Header { return f.header }
func (f *failingWriter) WriteHeader(int)     {}
func (f *failingWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.writes > f.n {
		return 0, errors.New("connection closed")
	}
	return len(p), nil
}

func TestMetricsEndpointStopsOnWriteError(t *testing.T) {
	w := &failingWriter{header: http.Header{}, n: 1}
	metricsHandler(gpuMetrics{Node: "n", UUID: "u"}).
		ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if w.writes != 2 {
		t.Fatalf("writes = %d, want 2 (stop after the first failure)", w.writes)
	}
}
