package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// benchServer answers instant, windowed and timestamp() queries for
// the five DCGM metrics with one GPU per Node for nodes Nodes, the way
// Prometheus answers an unfiltered metric: every Node in every
// response. It counts requests.
func benchServer(b *testing.B, nodes int, requests *atomic.Int64) *httptest.Server {
	b.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		now := time.Now()
		value := "20"
		if strings.Contains(r.URL.Query().Get("query"), "timestamp(") {
			value = fmt.Sprint(now.Add(-5 * time.Second).Unix())
		}
		var sb strings.Builder
		for i := range nodes {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `{"metric":{"node":"node-%03d","UUID":"GPU-%03d"},"value":[%d,%q]}`,
				i, i, now.Unix(), value)
		}
		_, _ = fmt.Fprintf(w,
			`{"status":"success","data":{"resultType":"vector","result":[%s]}}`, sb.String())
	}))
	b.Cleanup(server.Close)
	return server
}

// BenchmarkFetchNode measures one Node fetch on a 3-Node cluster
// without and with a window (5 and 11 queries).
func BenchmarkFetchNode(b *testing.B) {
	for _, window := range []time.Duration{0, time.Minute} {
		b.Run(fmt.Sprintf("window=%v", window), func(b *testing.B) {
			var requests atomic.Int64
			client := NewPrometheusClient(benchServer(b, 3, &requests).URL)
			client.Window = window
			b.ReportAllocs()
			for b.Loop() {
				if _, err := client.FetchNode(context.Background(), "node-001"); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(requests.Load())/float64(b.N), "queries/op")
		})
	}
}
