package snapshot

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

// benchLatency is added to every Prometheus request, a small in-cluster
// round trip.
const benchLatency = time.Millisecond

// benchPrometheus answers every query with one GPU per Node for nodes
// Nodes, after benchLatency, and counts requests.
func benchPrometheus(b *testing.B, nodes int, requests *atomic.Int64) *httptest.Server {
	b.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(benchLatency)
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

// BenchmarkBuild measures one snapshot: Nodes are fetched one at a
// time, and each response carries every Node's series.
func BenchmarkBuild(b *testing.B) {
	for _, nodes := range []int{3, 30, 100} {
		for _, window := range []time.Duration{0, time.Minute} {
			b.Run(fmt.Sprintf("nodes=%d/window=%v", nodes, window), func(b *testing.B) {
				var requests atomic.Int64
				client := telemetry.NewPrometheusClient(benchPrometheus(b, nodes, &requests).URL)
				client.Window = window
				builder := NewBuilder(client)

				list := make([]corev1.Node, 0, nodes)
				for i := range nodes {
					list = append(list, readyNode(fmt.Sprintf("node-%03d", i)))
				}

				for b.Loop() {
					snap, err := builder.Build(context.Background(), list, nil)
					if err != nil {
						b.Fatal(err)
					}
					if len(snap.Candidates) != nodes {
						b.Fatalf("got %d candidates, want %d", len(snap.Candidates), nodes)
					}
				}
				b.ReportMetric(float64(requests.Load())/float64(b.N), "queries/op")
			})
		}
	}
}
