package telemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DCGM exporter metric names queried by FetchNode. All memory metrics
// are in MiB.
const (
	MetricTemperature    = "DCGM_FI_DEV_GPU_TEMP"
	MetricUtilization    = "DCGM_FI_DEV_GPU_UTIL"
	MetricMemoryUsed     = "DCGM_FI_DEV_FB_USED"
	MetricMemoryFree     = "DCGM_FI_DEV_FB_FREE"
	MetricMemoryReserved = "DCGM_FI_DEV_FB_RESERVED"
)

type PrometheusClient struct {
	BaseURL      string
	HTTP         *http.Client
	FetchTimeout time.Duration

	// Window smooths readings over the last Window of scrapes. Zero
	// keeps instant queries: every reading is the latest sample and is
	// stamped with the query time. It must be a whole number of
	// milliseconds and not negative.
	//
	// With a window, FetchNode groups series by (node, UUID), so series
	// of one GPU from several exporter Pods are merged rather than
	// rejected as duplicates. Temperature and utilization are window
	// averages, PeakTemperatureCelsius is the window maximum, free
	// memory the window minimum and used and reserved memory the window
	// maximum: memory never looks more available than in any scrape of
	// the window. Every reading is stamped with the scrape time of the
	// latest sample (PromQL timestamp()), and a GPU whose latest sample
	// is gone has no reading, so a removed exporter disappears as fast
	// as with instant queries.
	Window time.Duration
}

var _ Client = (*PrometheusClient)(nil)

func NewPrometheusClient(baseURL string) *PrometheusClient {
	return &PrometheusClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP: &http.Client{
			Timeout: 5 * time.Second,
		},
		FetchTimeout: 5 * time.Second,
	}
}

type promResponse struct {
	Status    string `json:"status"`
	Error     string `json:"error"`
	ErrorType string `json:"errorType"`
	Data      struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []json.RawMessage `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// query evaluates expr as an instant query and returns the readings of
// nodeName by GPU UUID, stamped with the sample timestamps Prometheus
// returns.
func (c *PrometheusClient) query(
	ctx context.Context,
	expr string,
	nodeName string,
) (map[string]Reading, error) {

	if c.BaseURL == "" {
		return nil, fmt.Errorf("Prometheus URL is required") //nolint:staticcheck // Prometheus is a proper noun
	}

	endpoint, err := url.Parse(c.BaseURL + "/api/v1/query")
	if err != nil {
		return nil, fmt.Errorf("invalid Prometheus URL: %w", err)
	}

	// Query a specific Node without interpolating raw input into PromQL.
	// Select by node labels after receiving the vector. expr is built
	// only from metric names and the window, never from input.
	params := endpoint.Query()
	params.Set("query", expr)
	endpoint.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, endpoint.String(), nil,
	)
	if err != nil {
		return nil, err
	}

	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Prometheus request failed: %w", err) //nolint:staticcheck // Prometheus is a proper noun
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf( //nolint:staticcheck // Prometheus is a proper noun
			"Prometheus returned HTTP %d", resp.StatusCode,
		)
	}

	var result promResponse
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("invalid Prometheus JSON: %w", err)
	}

	if result.Status != "success" {
		return nil, fmt.Errorf( //nolint:staticcheck // Prometheus is a proper noun
			"Prometheus query error (%s): %s",
			result.ErrorType, result.Error,
		)
	}

	if result.Data.ResultType != "vector" {
		return nil, fmt.Errorf(
			"unexpected result type: %s", result.Data.ResultType,
		)
	}

	readings := make(map[string]Reading)

	for _, item := range result.Data.Result {
		if item.Metric["node"] != nodeName {
			continue
		}

		uuid := item.Metric["UUID"]
		if uuid == "" {
			return nil, fmt.Errorf("missing GPU UUID")
		}

		if _, exists := readings[uuid]; exists {
			return nil, fmt.Errorf("duplicate GPU UUID: %s", uuid)
		}

		if len(item.Value) != 2 {
			return nil, fmt.Errorf("invalid sample for GPU %s", uuid)
		}

		var timestamp float64
		var valueString string

		if err := json.Unmarshal(item.Value[0], &timestamp); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(item.Value[1], &valueString); err != nil {
			return nil, err
		}

		value, err := strconv.ParseFloat(valueString, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf(
				"invalid metric value for GPU %s: %s",
				uuid, valueString,
			)
		}

		observedAt, ok := unixTime(timestamp)
		if !ok {
			return nil, fmt.Errorf("invalid timestamp for GPU %s", uuid)
		}

		readings[uuid] = Reading{
			Value:      value,
			ObservedAt: observedAt,
		}
	}

	return readings, nil
}

// unixTime converts Prometheus seconds since the epoch. It reports
// false for values that are not finite, not positive or too large.
func unixTime(seconds float64) (time.Time, bool) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) ||
		seconds <= 0 || seconds > float64(math.MaxInt64)/1e9 {
		return time.Time{}, false
	}
	whole, fraction := math.Modf(seconds)
	return time.Unix(int64(whole), int64(math.Round(fraction*1e9))).UTC(), true
}

// Aggregations of a windowed query, used both over time and across
// the series of one GPU.
const (
	aggAvg = "avg"
	aggMin = "min"
	aggMax = "max"
)

// fetchSpec is one reading FetchNode fetches per GPU.
type fetchSpec struct {
	label  string
	metric string
	// over is the aggregation inside and across series with a window:
	// avg, min or max.
	over string
	// peak marks a reading that exists only with a window.
	peak bool
	set  func(*Sample, *Reading)
}

var fetchSpecs = []fetchSpec{
	{
		label: MetricTemperature, metric: MetricTemperature, over: aggAvg,
		set: func(s *Sample, r *Reading) { s.TemperatureCelsius = r },
	},
	{
		label: MetricTemperature + " peak", metric: MetricTemperature, over: aggMax, peak: true,
		set: func(s *Sample, r *Reading) { s.PeakTemperatureCelsius = r },
	},
	{
		label: MetricUtilization, metric: MetricUtilization, over: aggAvg,
		set: func(s *Sample, r *Reading) { s.UtilizationPercent = r },
	},
	{
		label: MetricMemoryUsed, metric: MetricMemoryUsed, over: aggMax,
		set: func(s *Sample, r *Reading) { s.MemoryUsedMiB = r },
	},
	{
		label: MetricMemoryFree, metric: MetricMemoryFree, over: aggMin,
		set: func(s *Sample, r *Reading) { s.MemoryFreeMiB = r },
	},
	{
		label: MetricMemoryReserved, metric: MetricMemoryReserved, over: aggMax,
		set: func(s *Sample, r *Reading) { s.MemoryReservedMiB = r },
	},
}

// windowedQuery smooths metric over window and merges the series of
// one GPU on one Node.
func windowedQuery(metric, over string, window time.Duration) string {
	return fmt.Sprintf("%s by (node, UUID) (%s_over_time(%s[%dms]))",
		over, over, metric, window.Milliseconds())
}

// scrapeTimeQuery returns the scrape time of the latest sample of
// metric per GPU on one Node.
func scrapeTimeQuery(metric string) string {
	return fmt.Sprintf("max by (node, UUID) (timestamp(%s))", metric)
}

// FetchNode returns one Sample per GPU reported for nodeName. Without
// a Window every reading is an instant query; see Window for the
// smoothed queries. Readings that are missing stay nil.
func (c *PrometheusClient) FetchNode(
	ctx context.Context,
	nodeName string,
) ([]Sample, error) {

	if nodeName == "" {
		return nil, fmt.Errorf("node name is required")
	}
	if c.Window < 0 || c.Window%time.Millisecond != 0 {
		return nil, fmt.Errorf(
			"telemetry window must be a non-negative whole number of milliseconds, got %v",
			c.Window,
		)
	}

	// All sequential metric queries share one deadline.
	// A zero-value client falls back to the default budget.
	timeout := c.FetchTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	samples := make(map[string]*Sample)
	scrapeTimes := make(map[string]map[string]time.Time)

	for _, spec := range fetchSpecs {
		if spec.peak && c.Window == 0 {
			continue
		}

		readings, err := c.fetchReadings(ctx, spec, nodeName, scrapeTimes)
		if err != nil {
			return nil, err
		}

		for uuid, reading := range readings {
			sample := samples[uuid]
			if sample == nil {
				sample = &Sample{
					NodeName: nodeName,
					GPUUUID:  uuid,
				}
				samples[uuid] = sample
			}

			r := reading
			spec.set(sample, &r)
		}
	}

	result := make([]Sample, 0, len(samples))

	for _, sample := range samples {
		if err := sample.Validate(); err != nil {
			return nil, err
		}
		result = append(result, *sample)
	}

	// Deterministic ordering simplifies testing and downstream consumers.
	slices.SortFunc(result, func(a, b Sample) int {
		return cmp.Compare(a.GPUUUID, b.GPUUUID)
	})

	return result, nil
}

// fetchReadings fetches one reading per GPU of nodeName. With a window
// each reading is restamped with its metric's latest scrape time, and
// readings without one are dropped. scrapeTimes caches the scrape
// times per metric across calls of one FetchNode.
func (c *PrometheusClient) fetchReadings(
	ctx context.Context,
	spec fetchSpec,
	nodeName string,
	scrapeTimes map[string]map[string]time.Time,
) (map[string]Reading, error) {
	if c.Window == 0 {
		readings, err := c.query(ctx, spec.metric, nodeName)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.label, err)
		}
		return readings, nil
	}

	readings, err := c.query(ctx, windowedQuery(spec.metric, spec.over, c.Window), nodeName)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", spec.label, err)
	}

	times, ok := scrapeTimes[spec.metric]
	if !ok {
		times, err = c.fetchScrapeTimes(ctx, spec.metric, nodeName)
		if err != nil {
			return nil, fmt.Errorf("%s timestamp: %w", spec.metric, err)
		}
		scrapeTimes[spec.metric] = times
	}

	for uuid, r := range readings {
		observedAt, ok := times[uuid]
		if !ok {
			delete(readings, uuid)
			continue
		}
		r.ObservedAt = observedAt
		readings[uuid] = r
	}
	return readings, nil
}

// fetchScrapeTimes returns the scrape time of the latest sample of
// metric for each GPU of nodeName.
func (c *PrometheusClient) fetchScrapeTimes(
	ctx context.Context,
	metric string,
	nodeName string,
) (map[string]time.Time, error) {
	readings, err := c.query(ctx, scrapeTimeQuery(metric), nodeName)
	if err != nil {
		return nil, err
	}
	times := make(map[string]time.Time, len(readings))
	for uuid, r := range readings {
		t, ok := unixTime(r.Value)
		if !ok {
			return nil, fmt.Errorf("invalid scrape time for GPU %s: %v", uuid, r.Value)
		}
		times[uuid] = t
	}
	return times, nil
}
