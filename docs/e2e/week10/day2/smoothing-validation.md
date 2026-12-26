# Week 10 Day 2 — Telemetry Smoothing in kind

Run on 12/25 during Week 11 Day 5. The run was carried over twice: in
Week 10 the host disk was full, and Docker Desktop then stayed down.
The benchmarks in `benchmarks.txt` are from 12/15.

## Objective

Check the Week 10 Day 1 smoothed telemetry client
(`-telemetry-window`, default `1m`) against a real Prometheus, as
planned in `docs/design/week10/decision-api.md` (Day 2):

1. Window `1m` and `0` agree on a quiet cluster.
2. An exporter rollout does not fail the Node with the window.
3. A removed exporter disappears as fast as with instant queries.
4. A one-scrape spike is reported with its peak for up to 1 m.
5. A Prometheus outage is reported with the failed Node count.
6. The winner changes less often with the window.
7. Wall time of one decision, window `0` vs `1m`.

## Environment

The cluster, Prometheus and exporters are the Week 11 Day 5 ones
(`docs/e2e/week11/day5/kind-config.yaml`, `prometheus.yaml`,
`mock-exporters.yaml`), with the Week 9 Day 4 profiles.

| Item | Value |
|---|---|
| Cluster | kind `hymio-week11` (Kubernetes v1.37.0): 1 control plane, 3 workers |
| Prometheus | v3.13.3, 15 s scrape, Pod discovery in `hymio-monitoring` |
| Exporter | `hymio-mock-dcgm-exporter:week11-day5`, one DaemonSet per profile |
| Command | `scheduling-decision -prometheus-url http://127.0.0.1:19090` (port-forward to `svc/hymio-prometheus`) |

| Profile | Node | Temp °C | Util % | Free MiB |
|---|---|---|---|---|
| idle | hymio-week11-worker | 38 | 5 | 23040 |
| busy | hymio-week11-worker2 | 66 | 70 | 11776 |
| small | hymio-week11-worker3 | 45 | 20 | 3584 |
| (none) | hymio-week11-control-plane | No exporter | | |

Since Week 11 the snapshot evaluates taints. So the control plane is
`Untolerated` (its `NoSchedule` taint), not `NoGPUTelemetry`. It has
no GPU either way.

## Results

| # | Check | Expected | Result | File |
|---|---|---|---|---|
| 1 | Window `1m` vs `0` on a quiet cluster | Same winner | **Pass**: both select hymio-week11-worker (96.500, lead 10.500 over worker3) | `a1-*` |
| 2 | Rollout restart of the idle exporter | Window: Node stays `Included`, decision does not move; `0`: `TelemetryFailed` reproduced | **Pass**: with `0` the worker was `TelemetryFailed` from 01:34:59 to 01:35:08 and the winner moved to worker3; with `1m` it stayed `Included` and the winner never changed | `a2-exporter-rollout.txt` |
| 3 | Idle exporter DaemonSet deleted | GPU gone after 20–40 s, not 65 s | **Pass**: `NoGPUTelemetry` 21–25 s after the delete | `a3-exporter-removed.txt` |
| 4 | Spike to 90 °C on every 8th scrape | `TemperatureExceeded` with the peak detail for up to 1 m; average below the limit | **Pass**: rejected with "peak temperature 90 °C exceeds limit 80 °C (average 51 °C)" from 01:39:18 to 01:40:14 (about 61 s), then eligible again | `a4-temperature-spike.txt` |
| 5 | Prometheus scaled to 0 | `TelemetryUnavailable` with the failed Node count; exit 1 | **Pass**: "the telemetry fetch failed for 3 of 4 Nodes", exit 1 | `a5-*` |
| 6 | Winner change rate on noisy, equal GPUs | Window `1m` well below `0` | **Pass**, see below | `a6-flip-rate.txt` |
| 7 | Wall time of one decision | Window `1m` slower than `0`, both far below the 1 m budget | **Pass**: median 25.0 ms (`0`) vs 35.5 ms (`1m`), see below | `kind-timing.txt` |

In check 4 the first rows before 01:39:18 show the worker as absent.
That gap comes from replacing the exporter Pod to set the spike
variables. It is not a spike effect.

The `ObservedAt` age from check 1's expectation was not checked. The
JSON decision log does not carry it, and the text output does not
print it.

### Winner Change Rate

All three exporters were set to 55 °C ± 3 and 40 % ± 5 (uniform per
scrape, 15 s scrape interval). The command ran one decision per configuration every 7.5 s for
64 rounds:

| Configuration | Winner changes | Rate |
|---|---|---|
| window `0` | 24 / 63 | 38.1 % |
| window `1m` | 11 / 63 | 17.5 % |
| window `1m`, `-score-tolerance 2`, tie-break key, current placement | 2 / 63 | 3.2 % |

The window halves the change rate, and adding tolerance, key and current placement makes the winner almost stable. These
rates are per decision on three identical GPUs, with two decisions per
scrape. So they are higher than the Week 9 Day 5 simulation
(11.6 % / 3.1–6.2 % / 1.6–2.2 %, per scrape, mixed profiles). The
ordering is the same.

### Decision Wall Time

The whole command was timed: process start, kubeconfig, Node list, 3
GPU Nodes fetched and the decision. There were 30 runs per window,
interleaved, through `kubectl port-forward`.

| Window | Median | p90 | Min | Max |
|---|---|---|---|---|
| `0` (5 queries per Node) | 25.0 ms | 31.2 ms | 22.0 ms | 41.9 ms |
| `1m` (11 queries per Node) | 35.5 ms | 40.3 ms | 30.5 ms | 43.1 ms |

The window costs about 10 ms per decision on this cluster. This
matches the `BenchmarkBuild` estimate for 3 Nodes (20 vs 45 ms with
1 ms per request): the real per-request latency through the
port-forward is below 1 ms. The Day 2 decision stands: one query per
metric for all Nodes is not needed yet.

## Findings

| # | Finding | Action |
|---|---|---|
| 1 | The flip rate is measured per decision, not per scrape, so it is not directly comparable with the simulation | Recorded; the ordering matches |
| 2 | The `ObservedAt` age is not in the decision log | Week 12: add it to the log values if still wanted |
