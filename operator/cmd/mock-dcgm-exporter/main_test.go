package main

import (
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testNode = "gpu-node-1"
	testUUID = "GPU-test-001"
)

func TestMetricsEndpoint(t *testing.T) {
	handler := metricsHandler(gpuMetrics{
		Node: testNode, UUID: testUUID,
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
		Node: testNode, UUID: testUUID,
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

func TestParseBoolEnv(t *testing.T) {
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
			got, err := parseBoolEnv(omitMemoryCapacityEnv, tt.value)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseBoolEnv(%q) error = %v, wantErr = %v",
					tt.value, err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), omitMemoryCapacityEnv) {
				t.Fatalf("error %q does not name the variable", err)
			}
			if got != tt.wantOmit {
				t.Fatalf("parseBoolEnv(%q) = %v, want %v",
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

func TestMetricsEndpointWithoutNodeLabel(t *testing.T) {
	rec := httptest.NewRecorder()
	metricsHandler(gpuMetrics{
		Node: testNode, UUID: testUUID, Temperature: 68, OmitNodeLabel: true,
	}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	body := rec.Body.String()
	if !strings.Contains(body, `DCGM_FI_DEV_GPU_TEMP{UUID="GPU-test-001"} 68`) {
		t.Errorf("missing series without node label:\n%s", body)
	}
	if strings.Contains(body, "node=") {
		t.Errorf("node label still present:\n%s", body)
	}
}

func TestLoadConfig(t *testing.T) {
	defaults := gpuMetrics{
		Node: "hymio-dev-control-plane", UUID: "GPU-MOCK-001",
		Temperature: 68, Utilization: 72, MemoryMiB: 4096,
		MemoryFreeMiB: 19968, MemoryReservedMiB: 512,
	}

	tests := []struct {
		name    string
		env     map[string]string
		want    func(m *gpuMetrics)
		wantErr string
	}{
		{name: "defaults", want: func(*gpuMetrics) {}},
		{
			name: "every value overridden",
			env: map[string]string{
				"MOCK_NODE_NAME":  "kind-worker2",
				"MOCK_GPU_UUID":   "GPU-MOCK-kind-worker2",
				temperatureEnv:    "41.5",
				utilizationEnv:    "0",
				memoryUsedEnv:     "1024",
				memoryFreeEnv:     "23040",
				memoryReservedEnv: "512",
				omitNodeLabelEnv:  "true",
			},
			want: func(m *gpuMetrics) {
				m.Node, m.UUID = "kind-worker2", "GPU-MOCK-kind-worker2"
				m.Temperature, m.Utilization = 41.5, 0
				m.MemoryMiB, m.MemoryFreeMiB, m.MemoryReservedMiB = 1024, 23040, 512
				m.OmitNodeLabel = true
			},
		},
		{
			name: "memory capacity omitted",
			env:  map[string]string{omitMemoryCapacityEnv: "1"},
			want: func(m *gpuMetrics) { m.OmitMemoryCapacity = true },
		},
		{name: "invalid temperature", env: map[string]string{temperatureEnv: "hot"}, wantErr: temperatureEnv},
		{name: "invalid free memory", env: map[string]string{memoryFreeEnv: "20 GiB"}, wantErr: memoryFreeEnv},
		{
			name:    "invalid capacity switch",
			env:     map[string]string{omitMemoryCapacityEnv: "yes"},
			wantErr: omitMemoryCapacityEnv,
		},
		{name: "invalid node switch", env: map[string]string{omitNodeLabelEnv: "ture"}, wantErr: omitNodeLabelEnv},
		{
			name: "variation",
			env: map[string]string{
				temperatureJitterEnv: "1",
				utilizationJitterEnv: "2",
				spikeTemperatureEnv:  "85",
				spikeEveryEnv:        "8",
			},
			want: func(m *gpuMetrics) {
				m.TemperatureJitter, m.UtilizationJitter = 1, 2
				m.SpikeTemperature, m.SpikeEvery = 85, 8
			},
		},
		{name: "negative jitter", env: map[string]string{utilizationJitterEnv: "-1"}, wantErr: "jitter must not be negative"},
		{name: "invalid spike interval", env: map[string]string{spikeEveryEnv: "1.5"}, wantErr: spikeEveryEnv},
		{name: "negative spike interval", env: map[string]string{spikeEveryEnv: "-2"}, wantErr: spikeEveryEnv},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := loadConfig(func(key string) string { return tt.env[key] })
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("loadConfig() error = %v, want one naming %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := defaults
			tt.want(&want)
			if got != want {
				t.Fatalf("loadConfig() = %+v, want %+v", got, want)
			}
		})
	}
}

// scrape returns the temperature and utilization lines of one scrape.
func scrape(t *testing.T, h http.Handler) (temperature, utilization string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.SplitSeq(rec.Body.String(), "\n") {
		switch {
		case strings.HasPrefix(line, "DCGM_FI_DEV_GPU_TEMP{"):
			temperature = line[strings.LastIndex(line, " ")+1:]
		case strings.HasPrefix(line, "DCGM_FI_DEV_GPU_UTIL{"):
			utilization = line[strings.LastIndex(line, " ")+1:]
		}
	}
	return temperature, utilization
}

func TestMetricsEndpointVariation(t *testing.T) {
	// randomFloat cycles through 0, 0.5 and 0.9999: noise -J, 0, about +J.
	values := []float64{0, 0.5, 0.9999}
	calls := 0
	randomFloat = func() float64 {
		v := values[calls%len(values)]
		calls++
		return v
	}
	t.Cleanup(func() { randomFloat = rand.Float64 })

	h := metricsHandler(gpuMetrics{
		Node: testNode, UUID: testUUID,
		Temperature: 50, Utilization: 99,
		TemperatureJitter: 1, UtilizationJitter: 2,
		SpikeTemperature: 85, SpikeEvery: 3,
	})

	// Each scrape draws temperature noise, then utilization noise; a
	// spike scrape draws too but serves the spike value.
	want := []struct{ temperature, utilization string }{
		{"49", "99"},      // temp 0 → −1; util 0.5 → +0
		{"50.9998", "97"}, // temp 0.9999 → +0.9998; util 0 → −2
		{"85", "100"},     // scrape 3: spike; util 0.9999 → +1.9996, clamped to 100
		{"49", "99"},      // temp 0 → −1; util 0.5 → +0
		{"50.9998", "97"}, // temp 0.9999; util 0 → −2
	}
	for i, w := range want {
		temperature, utilization := scrape(t, h)
		if temperature != w.temperature || utilization != w.utilization {
			t.Fatalf("scrape %d: temperature %s, utilization %s; want %s, %s",
				i+1, temperature, utilization, w.temperature, w.utilization)
		}
	}
}

func TestMetricsEndpointConstantByDefault(t *testing.T) {
	randomFloat = func() float64 { t.Fatal("random source used without jitter"); return 0 }
	t.Cleanup(func() { randomFloat = rand.Float64 })

	h := metricsHandler(gpuMetrics{Node: testNode, UUID: testUUID, Temperature: 68, Utilization: 72})
	for range 3 {
		if temperature, utilization := scrape(t, h); temperature != "68" || utilization != "72" {
			t.Fatalf("got %s, %s; want 68, 72", temperature, utilization)
		}
	}
}
