package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// omitMemoryCapacityEnv set to true removes the free and reserved
// memory series, modelling an exporter without those counters.
const omitMemoryCapacityEnv = "MOCK_OMIT_MEMORY_CAPACITY"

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
}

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

func metricsHandler(m gpuMetrics) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "ok")
	})

	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		labels := fmt.Sprintf(
			`node="%s",UUID="%s"`,
			escapeLabel(m.Node), escapeLabel(m.UUID),
		)

		gauges := []gauge{
			{"DCGM_FI_DEV_GPU_TEMP", "Mock GPU temperature in Celsius.", m.Temperature},
			{"DCGM_FI_DEV_GPU_UTIL", "Mock GPU utilization percentage.", m.Utilization},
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
	node := os.Getenv("MOCK_NODE_NAME")
	if node == "" {
		node = "hymio-dev-control-plane"
	}

	uuid := os.Getenv("MOCK_GPU_UUID")
	if uuid == "" {
		uuid = "GPU-MOCK-001"
	}

	omitMemoryCapacity, err := parseOmitMemoryCapacity(os.Getenv(omitMemoryCapacityEnv))
	if err != nil {
		log.Fatal(err)
	}

	addr := ":9400"
	log.Printf("Starting mock DCGM exporter on %s for node %s", addr, node)

	// A 24 GiB GPU: 4096 used + 19968 free + 512 reserved = 24576 MiB.
	err = http.ListenAndServe(addr, metricsHandler(gpuMetrics{
		Node:               node,
		UUID:               uuid,
		Temperature:        68,
		Utilization:        72,
		MemoryMiB:          4096,
		MemoryFreeMiB:      19968,
		MemoryReservedMiB:  512,
		OmitMemoryCapacity: omitMemoryCapacity,
	}))
	log.Fatal(err)
}

// parseOmitMemoryCapacity reads the omit switch. An empty value means
// false; anything strconv.ParseBool rejects is an error, so a typo
// cannot silently change which series are served.
func parseOmitMemoryCapacity(value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	omit, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: %w", omitMemoryCapacityEnv, value, err)
	}
	return omit, nil
}
