package telemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPrometheusClientMultipleGPUs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			values := map[string][]string{
				MetricTemperature:    {"68", "75"},
				MetricUtilization:    {"72", "90"},
				MetricMemoryUsed:     {"4096", "8192"},
				MetricMemoryFree:     {"19968", "15872"},
				MetricMemoryReserved: {"512", "512"},
			}

			metric := r.URL.Query().Get("query")
			result := make([]any, 0, 3)

			for i, uuid := range []string{gpu002, gpu001} {
				result = append(result, vectorSample(windowNode, uuid, values[metric][i]))
			}

			// Another Node should not appear in FetchNode results.
			result = append(result, vectorSample("gpu-node-2", "GPU-OTHER", "50"))

			writeVector(w, result)
		},
	))
	defer server.Close()

	client := NewPrometheusClient(server.URL)
	samples, err := client.FetchNode(
		context.Background(), windowNode,
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(samples) != 2 {
		t.Fatalf("expected 2 GPUs, got %d", len(samples))
	}

	// Results must be ordered deterministically by GPU UUID.
	if samples[0].GPUUUID != gpu001 ||
		samples[1].GPUUUID != gpu002 {
		t.Fatalf("unexpected GPU ordering: %+v", samples)
	}

	if samples[0].TemperatureCelsius.Value != 75 ||
		samples[1].TemperatureCelsius.Value != 68 {
		t.Fatal("incorrect GPU metric mapping")
	}

	if samples[0].MemoryFreeMiB.Value != 15872 ||
		samples[1].MemoryFreeMiB.Value != 19968 {
		t.Fatal("incorrect free memory mapping")
	}
}

func TestPrometheusClientMissingMetric(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			var result []any
			if r.URL.Query().Get("query") == MetricTemperature {
				result = append(result, vectorSample(windowNode, gpu001, "68"))
			}

			writeVector(w, result)
		},
	))
	defer server.Close()

	samples, err := NewPrometheusClient(server.URL).
		FetchNode(context.Background(), windowNode)
	if err != nil {
		t.Fatal(err)
	}

	if len(samples) != 1 ||
		samples[0].TemperatureCelsius == nil {
		t.Fatal("expected temperature reading")
	}

	if samples[0].UtilizationPercent != nil ||
		samples[0].MemoryUsedMiB != nil ||
		samples[0].MemoryFreeMiB != nil ||
		samples[0].MemoryReservedMiB != nil {
		t.Fatal("missing metrics must remain nil")
	}
}

func TestPrometheusClientMalformedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("{invalid-json"))
		},
	))
	defer server.Close()

	_, err := NewPrometheusClient(server.URL).
		FetchNode(context.Background(), windowNode)

	if err == nil {
		t.Fatal("expected JSON parsing error")
	}
}

func TestPrometheusClientInvalidValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			writeVector(w, []any{vectorSample(windowNode, gpu001, "NaN")})
		},
	))
	defer server.Close()

	_, err := NewPrometheusClient(server.URL).
		FetchNode(context.Background(), windowNode)

	if err == nil {
		t.Fatal("expected invalid metric value error")
	}
}

func TestPrometheusClientCancelledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		},
	))
	defer server.Close()

	ctx, cancel := context.WithTimeout(
		context.Background(), 50*time.Millisecond,
	)
	defer cancel()

	_, err := NewPrometheusClient(server.URL).
		FetchNode(ctx, windowNode)

	if err == nil {
		t.Fatal("expected context timeout error")
	}
}

// vectorSample is one series of an instant-vector result, stamped with a
// fixed scrape time.
func vectorSample(node, uuid, value string) map[string]any {
	return map[string]any{
		"metric": map[string]string{"node": node, "UUID": uuid},
		"value":  []any{1793159780.125, value},
	}
}

// writeVector writes a successful instant-vector query response.
func writeVector(w http.ResponseWriter, result []any) {
	if result == nil {
		result = []any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": "vector", "result": result},
	})
}
