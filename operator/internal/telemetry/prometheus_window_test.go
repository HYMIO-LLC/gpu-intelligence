package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// windowSeries is one result series of a fake Prometheus response.
type windowSeries struct {
	node, uuid, value string
}

// windowServer answers each PromQL expression from results and records
// every expression received. Unknown expressions return an empty
// vector; expressions in failing return HTTP 503.
type windowServer struct {
	mu      sync.Mutex
	queries []string
}

const (
	windowQueryTime = 1793159780.0
	windowGPU       = "GPU-1"
	windowNode      = "gpu-node-1"
)

func newWindowServer(
	t *testing.T,
	results map[string][]windowSeries,
	failing ...string,
) (*httptest.Server, *windowServer) {
	t.Helper()
	ws := &windowServer{}
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			expr := r.URL.Query().Get("query")
			ws.mu.Lock()
			ws.queries = append(ws.queries, expr)
			ws.mu.Unlock()

			if slices.Contains(failing, expr) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}

			var items []string
			for _, s := range results[expr] {
				items = append(items, fmt.Sprintf(
					`{"metric":{"node":%q,"UUID":%q},"value":[%v,%q]}`,
					s.node, s.uuid, windowQueryTime, s.value,
				))
			}
			_, _ = fmt.Fprintf(w,
				`{"status":"success","data":{"resultType":"vector","result":[%s]}}`,
				strings.Join(items, ","),
			)
		},
	))
	t.Cleanup(server.Close)
	return server, ws
}

func (ws *windowServer) received() []string {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return slices.Clone(ws.queries)
}

// windowResults returns a complete response set for one GPU on
// gpu-node-1 with a 1 m window and the given scrape time.
func windowResults(scrapeTime string) map[string][]windowSeries {
	gpu := func(v string) []windowSeries {
		return []windowSeries{{windowNode, windowGPU, v}}
	}
	return map[string][]windowSeries{
		"avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_TEMP[60000ms]))":    gpu("61.5"),
		"max by (node, UUID) (max_over_time(DCGM_FI_DEV_GPU_TEMP[60000ms]))":    gpu("79"),
		"avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_UTIL[60000ms]))":    gpu("42.25"),
		"max by (node, UUID) (max_over_time(DCGM_FI_DEV_FB_USED[60000ms]))":     gpu("6144"),
		"min by (node, UUID) (min_over_time(DCGM_FI_DEV_FB_FREE[60000ms]))":     gpu("17920"),
		"max by (node, UUID) (max_over_time(DCGM_FI_DEV_FB_RESERVED[60000ms]))": gpu("512"),
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_GPU_TEMP))":                 gpu(scrapeTime),
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_GPU_UTIL))":                 gpu(scrapeTime),
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_FB_USED))":                  gpu(scrapeTime),
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_FB_FREE))":                  gpu(scrapeTime),
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_FB_RESERVED))":              gpu(scrapeTime),
	}
}

func TestFetchNodeWindowQueries(t *testing.T) {
	server, ws := newWindowServer(t, windowResults("1793159771.5"))
	client := NewPrometheusClient(server.URL)
	client.Window = time.Minute

	samples, err := client.FetchNode(context.Background(), windowNode)
	if err != nil {
		t.Fatal(err)
	}

	wantQueries := []string{
		"avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_TEMP[60000ms]))",
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_GPU_TEMP))",
		"max by (node, UUID) (max_over_time(DCGM_FI_DEV_GPU_TEMP[60000ms]))",
		"avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_UTIL[60000ms]))",
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_GPU_UTIL))",
		"max by (node, UUID) (max_over_time(DCGM_FI_DEV_FB_USED[60000ms]))",
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_FB_USED))",
		"min by (node, UUID) (min_over_time(DCGM_FI_DEV_FB_FREE[60000ms]))",
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_FB_FREE))",
		"max by (node, UUID) (max_over_time(DCGM_FI_DEV_FB_RESERVED[60000ms]))",
		"max by (node, UUID) (timestamp(DCGM_FI_DEV_FB_RESERVED))",
	}
	if got := ws.received(); !slices.Equal(got, wantQueries) {
		t.Fatalf("queries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantQueries, "\n"))
	}

	if len(samples) != 1 {
		t.Fatalf("got %d samples, want 1", len(samples))
	}
	s := samples[0]

	// The scrape time, not the query time, stamps every reading.
	wantObservedAt := time.Unix(1793159771, 500_000_000).UTC()
	readings := []struct {
		name      string
		reading   *Reading
		wantValue float64
	}{
		{"temperature", s.TemperatureCelsius, 61.5},
		{"peak temperature", s.PeakTemperatureCelsius, 79},
		{"utilization", s.UtilizationPercent, 42.25},
		{"memory used", s.MemoryUsedMiB, 6144},
		{"memory free", s.MemoryFreeMiB, 17920},
		{"memory reserved", s.MemoryReservedMiB, 512},
	}
	for _, r := range readings {
		if r.reading == nil {
			t.Fatalf("%s reading is missing", r.name)
		}
		if r.reading.Value != r.wantValue {
			t.Errorf("%s = %v, want %v", r.name, r.reading.Value, r.wantValue)
		}
		if !r.reading.ObservedAt.Equal(wantObservedAt) {
			t.Errorf("%s observed at %v, want %v", r.name, r.reading.ObservedAt, wantObservedAt)
		}
	}
}

func TestFetchNodeWithoutWindowKeepsInstantQueries(t *testing.T) {
	results := map[string][]windowSeries{}
	for _, m := range []string{
		MetricTemperature, MetricUtilization, MetricMemoryUsed, MetricMemoryFree, MetricMemoryReserved,
	} {
		results[m] = []windowSeries{{windowNode, windowGPU, "10"}}
	}
	server, ws := newWindowServer(t, results)

	samples, err := NewPrometheusClient(server.URL).FetchNode(context.Background(), windowNode)
	if err != nil {
		t.Fatal(err)
	}

	wantQueries := []string{
		MetricTemperature, MetricUtilization, MetricMemoryUsed, MetricMemoryFree, MetricMemoryReserved,
	}
	if got := ws.received(); !slices.Equal(got, wantQueries) {
		t.Fatalf("queries = %q, want %q", got, wantQueries)
	}
	if len(samples) != 1 {
		t.Fatalf("got %d samples, want 1", len(samples))
	}
	if samples[0].PeakTemperatureCelsius != nil {
		t.Fatalf("peak temperature = %+v, want nil without a window", samples[0].PeakTemperatureCelsius)
	}
	wantObservedAt := time.Unix(int64(windowQueryTime), 0).UTC()
	if !samples[0].TemperatureCelsius.ObservedAt.Equal(wantObservedAt) {
		t.Fatalf("observed at %v, want the query time %v",
			samples[0].TemperatureCelsius.ObservedAt, wantObservedAt)
	}
}

func TestFetchNodeWindowDropsReadingsWithoutScrapeTime(t *testing.T) {
	results := windowResults("1793159771")
	// GPU-2 has smoothed values but its latest samples are gone: the
	// exporter was removed less than one window ago.
	for expr, series := range results {
		if !strings.Contains(expr, "timestamp(") {
			results[expr] = append(series, windowSeries{windowNode, "GPU-2", "30"})
		}
	}
	// GPU-1 lost only its utilization series.
	results["max by (node, UUID) (timestamp(DCGM_FI_DEV_GPU_UTIL))"] = nil

	server, _ := newWindowServer(t, results)
	client := NewPrometheusClient(server.URL)
	client.Window = time.Minute

	samples, err := client.FetchNode(context.Background(), windowNode)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].GPUUUID != windowGPU {
		t.Fatalf("samples = %+v, want only GPU-1", samples)
	}
	if samples[0].UtilizationPercent != nil {
		t.Fatalf("utilization = %+v, want nil without a scrape time", samples[0].UtilizationPercent)
	}
	if samples[0].TemperatureCelsius == nil || samples[0].PeakTemperatureCelsius == nil {
		t.Fatalf("temperature readings missing: %+v", samples[0])
	}
}

func TestFetchNodeWindowSelectsNode(t *testing.T) {
	results := windowResults("1793159771")
	for expr, series := range results {
		results[expr] = append(series, windowSeries{"gpu-node-2", "GPU-9", "1"})
	}
	server, _ := newWindowServer(t, results)
	client := NewPrometheusClient(server.URL)
	client.Window = time.Minute

	samples, err := client.FetchNode(context.Background(), windowNode)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || samples[0].GPUUUID != windowGPU || samples[0].NodeName != windowNode {
		t.Fatalf("samples = %+v, want only gpu-node-1/GPU-1", samples)
	}
}

func TestFetchNodeWindowErrors(t *testing.T) {
	const tempTimestamp = "max by (node, UUID) (timestamp(DCGM_FI_DEV_GPU_TEMP))"
	const peak = "max by (node, UUID) (max_over_time(DCGM_FI_DEV_GPU_TEMP[60000ms]))"

	tests := []struct {
		name        string
		window      time.Duration
		edit        func(map[string][]windowSeries)
		failing     []string
		wantErr     string
		wantQueries bool
	}{
		{
			name:    "negative window",
			window:  -time.Minute,
			wantErr: "telemetry window must be a non-negative whole number of milliseconds",
		},
		{
			name:    "window below a millisecond step",
			window:  time.Minute + time.Microsecond,
			wantErr: "telemetry window must be a non-negative whole number of milliseconds",
		},
		{
			name:        "scrape time query fails",
			window:      time.Minute,
			failing:     []string{tempTimestamp},
			wantErr:     "DCGM_FI_DEV_GPU_TEMP timestamp: Prometheus returned HTTP 503",
			wantQueries: true,
		},
		{
			name:        "peak query fails",
			window:      time.Minute,
			failing:     []string{peak},
			wantErr:     "DCGM_FI_DEV_GPU_TEMP peak: Prometheus returned HTTP 503",
			wantQueries: true,
		},
		{
			name:   "negative scrape time",
			window: time.Minute,
			edit: func(r map[string][]windowSeries) {
				r[tempTimestamp] = []windowSeries{{windowNode, windowGPU, "-5"}}
			},
			wantErr:     "invalid scrape time for GPU GPU-1",
			wantQueries: true,
		},
		{
			name:   "duplicate series after grouping",
			window: time.Minute,
			edit: func(r map[string][]windowSeries) {
				r[peak] = append(r[peak], windowSeries{windowNode, windowGPU, "80"})
			},
			wantErr:     "duplicate GPU UUID: GPU-1",
			wantQueries: true,
		},
		{
			name:   "invalid peak value",
			window: time.Minute,
			edit: func(r map[string][]windowSeries) {
				r[peak] = []windowSeries{{windowNode, windowGPU, "-300"}}
			},
			wantErr:     "invalid peak temperature value",
			wantQueries: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results := windowResults("1793159771")
			if tt.edit != nil {
				tt.edit(results)
			}
			server, ws := newWindowServer(t, results, tt.failing...)
			client := NewPrometheusClient(server.URL)
			client.Window = tt.window

			samples, err := client.FetchNode(context.Background(), windowNode)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			if samples != nil {
				t.Fatalf("samples = %+v, want nil on error", samples)
			}
			if got := len(ws.received()) > 0; got != tt.wantQueries {
				t.Fatalf("queries sent = %v, want %v", got, tt.wantQueries)
			}
		})
	}
}
