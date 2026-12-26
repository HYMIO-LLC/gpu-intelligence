# Week 11 Day 5 — Placement Requests and Smoothed Decisions in kind

## Objective

Close the kind work carried over from Week 10 Day 2 and validate the
Week 11 `GPUPlacementRequest` controller end to end:

1. The smoothed telemetry client (`-telemetry-window`) behaves in a
   real cluster as designed in `week10/decision-api.md` Day 2.
2. The controller, run by the manager against a real Prometheus,
   decides once, writes a memory claim to status, subtracts active
   claims from later decisions, deletes requests after their TTL,
   honours tolerations and reports `hymio_gpu_scheduling_*` metrics.
3. `make test-e2e` passes.

No Pod is bound in any step; a claim is only a status record.

## Environment

| Item | Value |
|---|---|
| Cluster | kind `hymio-week11` (Kubernetes v1.37.0): 1 control plane, 3 workers (`kind-config.yaml`) |
| Prometheus | v3.13.3, 15 s scrape, Pod discovery in `hymio-monitoring` (`prometheus.yaml`, from Week 9 Day 4) |
| Exporter | `hymio-mock-dcgm-exporter:week11-day5`, one DaemonSet per profile (`mock-exporters.yaml`) |
| Command | `scheduling-decision -prometheus-url http://127.0.0.1:19090` (port-forward to `svc/hymio-prometheus`) |
| Manager | `bin/manager` run locally: `PROMETHEUS_URL=http://127.0.0.1:19090`, `--placement-telemetry-window=1m`, `--claim-ttl=10m` (45 s in P9), metrics on `127.0.0.1:18080` without TLS |
| Docker | Docker Desktop 29.2.0, 10 CPU, 8 GiB |

GPU profiles are the Week 9 Day 4 ones. Each GPU has 24576 MiB; the
UUID is `GPU-MOCK-<Node name>`.

| Profile | Node | Temp °C | Util % | Free MiB |
|---|---|---|---|---|
| idle | hymio-week11-worker | 38 | 5 | 23040 |
| busy | hymio-week11-worker2 | 66 | 70 | 11776 |
| small | hymio-week11-worker3 | 45 | 20 | 3584 |
| (none) | hymio-week11-control-plane | No exporter | | |

Since Week 11 the snapshot evaluates taints. The control plane's
`node-role.kubernetes.io/control-plane:NoSchedule` taint now shows as
`Untolerated` instead of `NoGPUTelemetry` (as expected in the Week 11
design). No decision changes, because that Node has no GPU.

## Part A — Week 10 Day 2 Scenarios (decision command)

Recorded where the Week 10 plan puts them:
`docs/e2e/week10/day2/smoothing-validation.md` and its `a1-*` …
`a6-*` and `kind-timing.txt` files. Same cluster as below. All seven
checks pass:

- window `1m` and `0` agree on a quiet cluster;
- a rollout fails the Node only without the window;
- a removed exporter is gone after 21–25 s;
- a spike is reported with its peak for about 61 s;
- a Prometheus outage gives `TelemetryUnavailable`;
- the winner change rate drops from 38.1 % to 17.5 % with the window,
  and to 3.2 % with tolerance, key and current placement;
- the median decision takes 25.0 ms with window `0` and 35.5 ms with `1m`.

## Part B — `GPUPlacementRequest` Controller

| # | Check | Expected | Result | File |
|---|---|---|---|---|
| P1 | `kubectl apply` of the sample (8192 MiB, tolerance 2) | `Decided=Selected`, claim in status, `kubectl get gpr` columns | **Pass**: worker selected, score `96.500`, claim 8192 MiB with `expiresAt` = decision + 10 m. The status includes `nodeStates` and `reasons`; small (3584 MiB free) rejected `InsufficientMemory` | `p1-p4-claims.txt` |
| P2 | Second request, 12000 MiB | The worker's remaining memory is 23040 − 8192 = 14848 | **Pass**: worker selected again; busy (11776) rejected | `p1-p4-claims.txt` |
| P3 | Third request, 12000 MiB | Worker 2848 left, busy 11776, small 3584 → no GPU | **Pass**: `NoEligibleGPU`, "all 3 candidates rejected (InsufficientMemory 3)" | `p1-p4-claims.txt` |
| P4 | Delete the sample, then new requests | Claim released on delete | **Pass**: a 10000 MiB request now fits on the worker (11040 left). A 12000 MiB request was correctly rejected (11040 < 12000). P3 kept its decision (decide once) | `p1-p4-claims.txt` |
| P5 | `ttlSecondsAfterDecided: 30` | Deleted about 30 s after the decision | **Pass**: decided 01:55:11, gone 01:55:42 (31 s, 2 s polling) | `p5-ttl.txt` |
| P6 | Worker tainted `nvidia.com/gpu=reserved:NoSchedule` | Without a toleration the worker is `Untolerated`; with one it is selected | **Pass**: no toleration and `Equal` with the wrong value → worker2 (42.000); `Exists`, and `Equal` with the right value and no effect → worker (96.500). The command matches: without `-toleration` worker2, with `-toleration nvidia.com/gpu:NoSchedule` worker | `p6-tolerations.txt` |
| P7 | Prometheus scaled to 0 | `NoEligibleGPU`, `TelemetryUnavailable` | **Pass**: condition `NoEligibleGPU`, "there are no candidates; the telemetry fetch failed for 3 of 4 Nodes"; `nodeStates` `TelemetryFailed: 3`; no claim; log and metric cause `TelemetryUnavailable` | `p7-prometheus-down.txt` |
| P8 | Manager `/metrics` | `hymio_gpu_scheduling_*` per decision | **Pass**: 11 decisions = `selected` 8 + `LimitsExceeded` 2 + `TelemetryUnavailable` 1, i.e. one per request; decision duration 0.02–0.25 s (sum 0.52 s); `controller_runtime_reconcile_total` errors 0 | `p8-metrics.txt` |
| P9 | Claim TTL 45 s and manager restart | Claim held after the restart; released at `expiresAt` | **Pass**: p9-a (20000 MiB) claimed the worker. After stopping and starting the manager, p9-b (20000 MiB) got `NoEligibleGPU`. Once p9-a's claim expired (p9-a itself still present), p9-c (20000 MiB) was selected | `p9-claim-expiry-restart.txt` |

Not checked in kind:

- Leader election: the manager ran without `--leader-elect`. envtest
  covers the single-worker serialisation (20 concurrent reconciles,
  exactly 6 claims of 8000 MiB on a 50000 MiB GPU).
- An in-cluster deployment of the controller with `PROMETHEUS_URL`.
  `make test-e2e` deploys the manager without it, so the placement
  controller is not started there.

## Part C — `make test-e2e`

**Pass**: 2 of 2 specs ("should run successfully", "should ensure the
metrics endpoint is serving metrics") in 111 s. The target created and
deleted its own cluster `operator-test-e2e`. The summary is in
`make-test-e2e.txt`.

## Findings

| # | Finding | Action |
|---|---|---|
| 1 | P7: the condition reason is `NoEligibleGPU` for both "no GPU fits" and "telemetry outage". The cause is only in the summary text, the log and the metric label | Week 12: consider a `cause` field in status (or reason `TelemetryUnavailable`) so that clients can retry on outages without parsing text |
| 2 | The placement controller does not run in `make test-e2e` (no `PROMETHEUS_URL` in the default deployment) | Week 12: an e2e spec with Prometheus, or keep the manual record here |
