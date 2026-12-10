# Week 9 Day 4 — Read-Only Scheduling Decision in kind

## Objective

Run `cmd/scheduling-decision` against a multi-Node kind cluster with
the mock DCGM exporter (including the free and reserved memory series)
and confirm that:

1. Node rules, Filter reasons and the decision log behave as in the
   unit tests when the data comes from a real Prometheus.
2. The `node` label can be set by a Prometheus relabel rule, as the
   real dcgm-exporter needs.
3. The command needs no permission beyond listing Nodes and writes
   nothing.

No Pod is bound and no GPU is reserved in any step.

## Environment

| Item | Value |
|---|---|
| Cluster | kind `hymio-week9` (kind v0.33.0, Kubernetes v1.37.0): 1 control plane, 3 workers |
| Prometheus | v3.13.3, 15 s scrape, Pod discovery in `hymio-monitoring` |
| Exporter | `hymio-mock-dcgm-exporter:week9-day4`, one DaemonSet per profile |
| Command | `scheduling-decision -context kind-hymio-week9 -prometheus-url http://127.0.0.1:19090` (port-forward to `svc/hymio-prometheus`) |
| Request | Defaults (80 °C, 90 %, 2 m) unless stated; `-memory-request-mib 8192` where stated |

Files in this directory:

| File | Content |
|---|---|
| `kind-config.yaml` | Cluster, worker label `hymio.dev/mock-gpu-profile` |
| `prometheus.yaml` | Prometheus, Pod discovery RBAC, relabel rule |
| `mock-exporters.yaml` | Three exporter profiles |
| `conflicting-uuid-pod.yaml` | Extra exporter for the shared-UUID case |
| `node-reader-rbac.yaml` | ServiceAccount allowed to list Nodes only |
| `s1-*` … `s9-*` | Command output per scenario |
| `relabeled-series.txt` | Series labels after relabelling |

### GPU Profiles

Each GPU has 24576 MiB (used + free + reserved). The UUID is
`GPU-MOCK-<Node name>`, one GPU per Node.

| Profile | Node | Temp °C | Util % | Used | Free | Reserved |
|---|---|---|---|---|---|---|
| idle | hymio-week9-worker | 38 | 5 | 1024 | 23040 | 512 |
| busy | hymio-week9-worker2 | 66 | 70 | 12288 | 11776 | 512 |
| small | hymio-week9-worker3 | 45 | 20 | 20480 | 3584 | 512 |
| (none) | hymio-week9-control-plane | No exporter | | | | |

### Exporter Changes

The mock exporter gained environment variables so that each Node can
serve different values:

| Variable | Default |
|---|---|
| `MOCK_TEMPERATURE_CELSIUS`, `MOCK_UTILIZATION_PERCENT` | 68, 72 |
| `MOCK_MEMORY_USED_MIB`, `MOCK_MEMORY_FREE_MIB`, `MOCK_MEMORY_RESERVED_MIB` | 4096, 19968, 512 |
| `MOCK_OMIT_NODE_LABEL` | false; true serves `UUID` only, like the real dcgm-exporter |

Defaults are unchanged, so `deploy/monitoring` behaves as before. An
unparsable value stops the exporter instead of serving the default.

## Node Label by Relabelling

The exporters run with `MOCK_OMIT_NODE_LABEL=true`. Prometheus
discovers exporter Pods and copies the Pod's Node:

```yaml
- source_labels: [__meta_kubernetes_pod_node_name]
  target_label: node
```

`relabeled-series.txt`: every series carries the Node of its Pod, and
no `exported_node` label appears.

```
hymio-week9-worker2 GPU-MOCK-hymio-week9-worker2 mock-dcgm-exporter-busy-cb4gf False
hymio-week9-worker3 GPU-MOCK-hymio-week9-worker3 mock-dcgm-exporter-small-6b5t6 False
hymio-week9-worker GPU-MOCK-hymio-week9-worker mock-dcgm-exporter-idle-mklzv False
```

Result: PASS. The same rule is the one to use with the real
dcgm-exporter DaemonSet; it still needs confirming on a GPU Node.
Discovery needs get/list/watch on Pods for Prometheus, not for the
operator.

## Scenarios

| # | Change | Request | Expected | Observed | Exit | Result |
|---|---|---|---|---|---|---|
| 1 | Baseline | 8192 MiB | worker (96.5); worker3 `InsufficientMemory`; control plane `NoGPUTelemetry` | As expected; margin 54.5 over worker2 | 0 | PASS |
| 2 | `kubectl cordon hymio-week9-worker` | 8192 MiB | worker `Unschedulable`, not fetched; worker2 wins | worker2 (42.0), the only eligible GPU | 0 | PASS |
| 3a | None | max 40 °C | worker2 and worker3 `TemperatureExceeded` | As expected; worker 69.5 | 0 | PASS |
| 3b | None | max 30 °C | No selection, `LimitsExceeded` | `TemperatureExceeded 3`, `LimitsExceeded` | 1 | PASS |
| 4 | Extra exporter on worker3 reporting worker's UUID | 8192 MiB | Both copies `ConflictingGPUNode`; worker2 wins | As expected; detail names the other Node | 0 | PASS |
| 5a | `MOCK_OMIT_MEMORY_CAPACITY=true` on idle | 8192 MiB | worker `UnknownMemoryCapacity` | As expected; worker2 wins | 0 | PASS |
| 5b | Same | none | Memory not checked; worker eligible | worker wins (96.5) | 0 | PASS |
| 6 | `rollout restart` of the idle exporter | none | See finding 1 | worker `TelemetryFailed` for about 20 s | 0 | Finding |
| 7 | Delete the busy exporter DaemonSet | none | worker2 `NoGPUTelemetry` | After 21 s (Pod termination); no error | 0 | PASS |
| 8 | Prometheus URL `http://127.0.0.1:1` | none | Every Node `TelemetryFailed`, no selection, no crash | As expected; `nodeStates {"TelemetryFailed":4}` | 1 | PASS |
| 9 | ServiceAccount with `list nodes` only | 8192 MiB | Same decision as scenario 1 | Same decision | 0 | PASS |

Baseline log line (`s1-baseline-log.json`):

```json
{"time":"2026-12-10T15:34:49.821854-08:00","level":"INFO","msg":"GPU scheduling decision","evaluatedAt":"2026-12-10T23:34:49Z","found":true,"candidates":3,"eligible":2,"rejected":1,"reasons":{"InsufficientMemory":1},"scoreTolerance":0,"tieBreakKeySet":false,"memoryRequestMiB":8192,"selectedNode":"hymio-week9-worker","selectedGPU":"GPU-MOCK-hymio-week9-worker","score":96.5,"runnerUpNode":"hymio-week9-worker2","runnerUpGPU":"GPU-MOCK-hymio-week9-worker2","margin":54.5,"topGroup":1,"nodes":4,"nodeStates":{"Included":3,"NoGPUTelemetry":1}}
```

### Read-Only Check

`s9-least-privilege.txt`, as `scheduling-decision-reader`:

| Permission | Allowed |
|---|---|
| list nodes | yes |
| get, watch, patch nodes | no |
| create pods/binding | no |
| list pods | no |

The command produced the scenario 1 decision with these rights, so it
needs nothing beyond listing Nodes, and it cannot bind or modify
anything with them.

### Fetch Cost

Three GPU Nodes, 15 instant queries: the whole command (Node list,
snapshot, decision) took 0.03 s wall time against the port-forward.
The one-query-per-metric change is not needed for the demo size.

## Findings

1. **Exporter restart makes the Node `TelemetryFailed` for about
   20 s.** During a rollout the old and the new Pod are both
   discovered, so each metric has two series with the same `node` and
   `UUID` (different `pod` and `instance`). `FetchNode` rejects the
   Node with `duplicate GPU UUID`, and the decision moved from worker to
   worker3 for 19 polls (`s6-exporter-restart.txt`, t+8 s to t+27 s).
   This fails closed, but it is a second source of decision flapping
   next to the busy-cluster score noise. Options for Day 5: aggregate
   by `(node, UUID)` in the query (for example `max by (node, UUID)`),
   or keep the series with the newest scrape timestamp.
2. **Reading age is the query time, not the scrape time.** Prometheus
   instant queries return the evaluation timestamp for every series
   (`timestamp(DCGM_FI_DEV_GPU_TEMP)` showed scrapes 6–26 s older), so
   `MaxTelemetryAge` never rejects a live reading. A series that
   stops being scraped disappears through Prometheus staleness (target
   gone or scrape failed) or after the 5-minute lookback, not after
   2 minutes. Recorded for the Day 5 smoothing decision, which changes
   the same queries.
3. **Every fetch failing reports `NoCandidates`.** With Prometheus
   unreachable the explanation says "there are no candidates", the
   same as an empty cluster. The log line still tells them apart
   (`nodeStates {"TelemetryFailed":4}`). A `TelemetryUnavailable`
   cause for this case would need the snapshot states in the
   explanation layer; to be decided in the Day 5 review.

## Cleanup

```sh
kubectl --context kind-hymio-week9 delete -f docs/e2e/week9/day4/node-reader-rbac.yaml
kind delete cluster --name hymio-week9
```
