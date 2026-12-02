package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// memoryServer serves one GPU on gpu-node-1. A metric missing from
// values returns an empty vector; a metric listed in failing returns
// HTTP 500.
func memoryServer(
	t *testing.T,
	values map[string]string,
	failing map[string]bool,
) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			metric := r.URL.Query().Get("query")
			if failing[metric] {
				http.Error(w, "unavailable", http.StatusInternalServerError)
				return
			}

			result := ""
			if value, ok := values[metric]; ok {
				result = fmt.Sprintf(
					`{"metric":{"node":"gpu-node-1","UUID":"GPU-001"},"value":[1793159780.125,%q]}`,
					value,
				)
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(
				w,
				`{"status":"success","data":{"resultType":"vector","result":[%s]}}`,
				result,
			)
		},
	))
	t.Cleanup(server.Close)
	return server
}

const nanValue = "NaN"

func baseMemoryValues() map[string]string {
	return map[string]string{
		MetricTemperature:    "68",
		MetricUtilization:    "72",
		MetricMemoryUsed:     "4096",
		MetricMemoryFree:     "19968",
		MetricMemoryReserved: "512",
	}
}

func TestPrometheusClientMemoryCapacityAbsent(t *testing.T) {
	tests := []struct {
		name         string
		omit         []string
		wantFree     bool
		wantReserved bool
	}{
		{
			name: "exporter without free and reserved series",
			omit: []string{MetricMemoryFree, MetricMemoryReserved},
		},
		{
			name:     "free only",
			omit:     []string{MetricMemoryReserved},
			wantFree: true,
		},
		{
			name:         "reserved only",
			omit:         []string{MetricMemoryFree},
			wantReserved: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := baseMemoryValues()
			for _, m := range tt.omit {
				delete(values, m)
			}
			server := memoryServer(t, values, nil)

			samples, err := NewPrometheusClient(server.URL).
				FetchNode(context.Background(), "gpu-node-1")
			if err != nil {
				t.Fatalf("FetchNode() unexpected error: %v", err)
			}
			if len(samples) != 1 {
				t.Fatalf("got %d samples, want 1", len(samples))
			}

			s := samples[0]
			if s.TemperatureCelsius == nil ||
				s.UtilizationPercent == nil ||
				s.MemoryUsedMiB == nil {
				t.Fatalf("existing readings must be unaffected: %+v", s)
			}
			if (s.MemoryFreeMiB != nil) != tt.wantFree {
				t.Errorf("MemoryFreeMiB = %+v, want present = %v",
					s.MemoryFreeMiB, tt.wantFree)
			}
			if (s.MemoryReservedMiB != nil) != tt.wantReserved {
				t.Errorf("MemoryReservedMiB = %+v, want present = %v",
					s.MemoryReservedMiB, tt.wantReserved)
			}
		})
	}
}

func TestPrometheusClientMemoryCapacityOnlyGPU(t *testing.T) {
	// A GPU that reports only free memory still yields a sample, with
	// the other readings nil.
	server := memoryServer(t, map[string]string{
		MetricMemoryFree: "1024",
	}, nil)

	samples, err := NewPrometheusClient(server.URL).
		FetchNode(context.Background(), "gpu-node-1")
	if err != nil {
		t.Fatalf("FetchNode() unexpected error: %v", err)
	}
	if len(samples) != 1 {
		t.Fatalf("got %d samples, want 1", len(samples))
	}

	s := samples[0]
	if s.MemoryFreeMiB == nil || s.MemoryFreeMiB.Value != 1024 {
		t.Fatalf("MemoryFreeMiB = %+v, want 1024", s.MemoryFreeMiB)
	}
	if s.TemperatureCelsius != nil ||
		s.UtilizationPercent != nil ||
		s.MemoryUsedMiB != nil ||
		s.MemoryReservedMiB != nil {
		t.Fatalf("missing metrics must remain nil: %+v", s)
	}
}

func TestPrometheusClientMemoryCapacityInvalidValue(t *testing.T) {
	tests := []struct {
		name    string
		metric  string
		value   string
		wantErr string
	}{
		{"negative free", MetricMemoryFree, "-1", "invalid memory free value"},
		{"NaN free", MetricMemoryFree, nanValue, MetricMemoryFree},
		{"+Inf free", MetricMemoryFree, "+Inf", MetricMemoryFree},
		{"-Inf free", MetricMemoryFree, "-Inf", MetricMemoryFree},
		{"negative reserved", MetricMemoryReserved, "-1", "invalid memory reserved value"},
		{"NaN reserved", MetricMemoryReserved, nanValue, MetricMemoryReserved},
		{"+Inf reserved", MetricMemoryReserved, "+Inf", MetricMemoryReserved},
		{"-Inf reserved", MetricMemoryReserved, "-Inf", MetricMemoryReserved},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := baseMemoryValues()
			values[tt.metric] = tt.value
			server := memoryServer(t, values, nil)

			samples, err := NewPrometheusClient(server.URL).
				FetchNode(context.Background(), "gpu-node-1")
			if err == nil {
				t.Fatalf("FetchNode() = %+v, want error", samples)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("FetchNode() error = %q, want it to contain %q",
					err, tt.wantErr)
			}
			if samples != nil {
				t.Fatalf("FetchNode() returned samples with an error: %+v", samples)
			}
		})
	}
}

func TestPrometheusClientMemoryCapacityQueryError(t *testing.T) {
	for _, metric := range []string{
		MetricMemoryFree,
		MetricMemoryReserved,
	} {
		t.Run(metric, func(t *testing.T) {
			server := memoryServer(t, baseMemoryValues(), map[string]bool{
				metric: true,
			})

			_, err := NewPrometheusClient(server.URL).
				FetchNode(context.Background(), "gpu-node-1")
			if err == nil {
				t.Fatal("FetchNode() error = nil, want query error")
			}
			if !strings.Contains(err.Error(), metric) {
				t.Fatalf("FetchNode() error = %q, want it to name %s", err, metric)
			}
		})
	}
}

func TestPrometheusClientMemoryCapacityZero(t *testing.T) {
	// Zero free memory is a valid reading, not a missing one.
	values := baseMemoryValues()
	values[MetricMemoryFree] = "0"
	values[MetricMemoryReserved] = "0"
	server := memoryServer(t, values, nil)

	samples, err := NewPrometheusClient(server.URL).
		FetchNode(context.Background(), "gpu-node-1")
	if err != nil {
		t.Fatalf("FetchNode() unexpected error: %v", err)
	}
	s := samples[0]
	if s.MemoryFreeMiB == nil || s.MemoryFreeMiB.Value != 0 ||
		s.MemoryReservedMiB == nil || s.MemoryReservedMiB.Value != 0 {
		t.Fatalf("zero memory readings = %+v / %+v, want 0 / 0",
			s.MemoryFreeMiB, s.MemoryReservedMiB)
	}
}
