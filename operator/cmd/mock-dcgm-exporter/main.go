package main

import (
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

// omitMemoryCapacityEnv set to true removes the free and reserved
// memory series, modelling an exporter without those counters.
const omitMemoryCapacityEnv = "MOCK_OMIT_MEMORY_CAPACITY"

// omitNodeLabelEnv set to true removes the node label, modelling the
// real dcgm-exporter, which does not add one. Prometheus must then
// set it with a relabel rule.
const omitNodeLabelEnv = "MOCK_OMIT_NODE_LABEL"

// valueEnvs name the variables that override the served values. An
// unset or empty variable keeps the default.
const (
	temperatureEnv    = "MOCK_TEMPERATURE_CELSIUS"
	utilizationEnv    = "MOCK_UTILIZATION_PERCENT"
	memoryUsedEnv     = "MOCK_MEMORY_USED_MIB"
	memoryFreeEnv     = "MOCK_MEMORY_FREE_MIB"
	memoryReservedEnv = "MOCK_MEMORY_RESERVED_MIB"
)

// Variation variables make the served values change between scrapes,
// for smoothing tests. Unset or empty keeps constant values.
const (
	// temperatureJitterEnv and utilizationJitterEnv add uniform noise
	// in [-J, +J] to every scrape.
	temperatureJitterEnv = "MOCK_TEMPERATURE_JITTER_CELSIUS"
	utilizationJitterEnv = "MOCK_UTILIZATION_JITTER_PERCENT"
	// spikeTemperatureEnv is served instead of the temperature on every
	// spikeEveryEnv-th scrape.
	spikeTemperatureEnv = "MOCK_TEMPERATURE_SPIKE_CELSIUS"
	spikeEveryEnv       = "MOCK_TEMPERATURE_SPIKE_EVERY"
)

type gpuMetrics struct {
	Node              string
	UUID              string
	Temperature       float64
	Utilization       float64
	MemoryMiB         float64
	MemoryFreeMiB     float64
	MemoryReservedMiB float64
	// OmitMemoryCapacity drops DCGM_FI_DEV_FB_FREE and
	// DCGM_FI_DEV_FB_RESERVED from /metrics.
	OmitMemoryCapacity bool
	// OmitNodeLabel serves the series with the UUID label only.
	OmitNodeLabel bool

	// TemperatureJitter and UtilizationJitter add uniform noise in
	// [-J, +J] to each scrape. Zero serves constant values.
	// Utilization stays within [0, 100].
	TemperatureJitter float64
	UtilizationJitter float64
	// SpikeTemperature replaces the temperature, without jitter, on
	// every SpikeEvery-th scrape (counted from 1). Zero SpikeEvery
	// disables spikes.
	SpikeTemperature float64
	SpikeEvery       int
}

// randomFloat returns values in [0, 1); tests replace it.
var randomFloat = rand.Float64

func escapeLabel(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\n", "\\n")
	return strings.ReplaceAll(s, "\"", "\\\"")
}

// gauge is one single-sample gauge in the Prometheus text format.
type gauge struct {
	name  string
	help  string
	value float64
}

func (g gauge) write(w io.Writer, labels string) error {
	_, err := fmt.Fprintf(
		w,
		"# HELP %s %s\n# TYPE %s gauge\n%s{%s} %g\n",
		g.name, g.help, g.name, g.name, labels, g.value,
	)
	return err
}

// jitter returns uniform noise in [-amount, +amount].
func jitter(amount float64) float64 {
	if amount == 0 {
		return 0
	}
	return (2*randomFloat() - 1) * amount
}

// scrapeValues returns the temperature and utilization served on
// scrape number n (from 1).
func (m gpuMetrics) scrapeValues(n int64) (temperature, utilization float64) {
	temperature = m.Temperature + jitter(m.TemperatureJitter)
	if m.SpikeEvery > 0 && n%int64(m.SpikeEvery) == 0 {
		temperature = m.SpikeTemperature
	}
	utilization = min(max(m.Utilization+jitter(m.UtilizationJitter), 0), 100)
	return temperature, utilization
}

func metricsHandler(m gpuMetrics) http.Handler {
	mux := http.NewServeMux()
	var scrapes atomic.Int64

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, "ok")
	})

	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		labels := fmt.Sprintf(`UUID="%s"`, escapeLabel(m.UUID))
		if !m.OmitNodeLabel {
			labels = fmt.Sprintf(`node="%s",`, escapeLabel(m.Node)) + labels
		}

		temperature, utilization := m.scrapeValues(scrapes.Add(1))
		gauges := []gauge{
			{"DCGM_FI_DEV_GPU_TEMP", "Mock GPU temperature in Celsius.", temperature},
			{"DCGM_FI_DEV_GPU_UTIL", "Mock GPU utilization percentage.", utilization},
			{"DCGM_FI_DEV_FB_USED", "Mock framebuffer memory used in MiB.", m.MemoryMiB},
		}
		if !m.OmitMemoryCapacity {
			gauges = append(gauges,
				gauge{"DCGM_FI_DEV_FB_FREE", "Mock framebuffer memory free in MiB.", m.MemoryFreeMiB},
				gauge{"DCGM_FI_DEV_FB_RESERVED", "Mock framebuffer memory reserved in MiB.", m.MemoryReservedMiB},
			)
		}

		for _, g := range gauges {
			if err := g.write(w, labels); err != nil {
				log.Printf("Failed to write metric %s: %v", g.name, err)
				return
			}
		}
	})

	return mux
}

func main() {
	m, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}

	addr := ":9400"
	log.Printf("Starting mock DCGM exporter on %s for node %s, GPU %s", addr, m.Node, m.UUID)
	log.Fatal(http.ListenAndServe(addr, metricsHandler(m)))
}

// loadConfig reads the exporter settings from the environment.
//
// The defaults model a 24 GiB GPU: 4096 used + 19968 free + 512
// reserved = 24576 MiB, at 68 °C and 72 %. A value that does not parse
// is an error, so a typo cannot silently serve the default.
func loadConfig(getenv func(string) string) (gpuMetrics, error) {
	m := gpuMetrics{
		Node:              getenv("MOCK_NODE_NAME"),
		UUID:              getenv("MOCK_GPU_UUID"),
		Temperature:       68,
		Utilization:       72,
		MemoryMiB:         4096,
		MemoryFreeMiB:     19968,
		MemoryReservedMiB: 512,
	}
	if m.Node == "" {
		m.Node = "hymio-dev-control-plane"
	}
	if m.UUID == "" {
		m.UUID = "GPU-MOCK-001"
	}

	for _, v := range []struct {
		env    string
		target *float64
	}{
		{temperatureEnv, &m.Temperature},
		{utilizationEnv, &m.Utilization},
		{memoryUsedEnv, &m.MemoryMiB},
		{memoryFreeEnv, &m.MemoryFreeMiB},
		{memoryReservedEnv, &m.MemoryReservedMiB},
		{temperatureJitterEnv, &m.TemperatureJitter},
		{utilizationJitterEnv, &m.UtilizationJitter},
		{spikeTemperatureEnv, &m.SpikeTemperature},
	} {
		value := getenv(v.env)
		if value == "" {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return gpuMetrics{}, fmt.Errorf("invalid %s %q: %w", v.env, value, err)
		}
		*v.target = parsed
	}

	if m.TemperatureJitter < 0 || m.UtilizationJitter < 0 {
		return gpuMetrics{}, fmt.Errorf("jitter must not be negative")
	}
	if value := getenv(spikeEveryEnv); value != "" {
		every, err := strconv.Atoi(value)
		if err != nil || every < 0 {
			return gpuMetrics{}, fmt.Errorf("invalid %s %q: want a non-negative integer", spikeEveryEnv, value)
		}
		m.SpikeEvery = every
	}

	var err error
	if m.OmitMemoryCapacity, err = parseBoolEnv(omitMemoryCapacityEnv, getenv(omitMemoryCapacityEnv)); err != nil {
		return gpuMetrics{}, err
	}
	if m.OmitNodeLabel, err = parseBoolEnv(omitNodeLabelEnv, getenv(omitNodeLabelEnv)); err != nil {
		return gpuMetrics{}, err
	}
	return m, nil
}

// parseBoolEnv reads an on/off switch. An empty value means false;
// anything strconv.ParseBool rejects is an error, so a typo cannot
// silently change which series are served.
func parseBoolEnv(name, value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: %w", name, value, err)
	}
	return on, nil
}
