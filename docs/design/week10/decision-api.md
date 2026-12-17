# Week 10 — Smoothing and Decision API

## Schedule

Status: Day 1 done one day late (planned 12/14, committed 12/15); Days 2–5 **approved 12/15**. Dates follow the calendar week, as in Week 9 (Monday to Thursday, then Saturday).

| Day | Date | Work | Commit type |
|---|---|---|---|
| 1 | 12/14 | Smoothing and query change (Week 9 Day 5 decisions 1–7) in the telemetry client, Filter, explanation and decision command (done 12/15, `875b588`) | `feat` |
| 2 | 12/15 | kind validation of smoothing; fetch-cost and engine benchmarks as a baseline (benchmarks done 12/15, `e2e9b69`; kind run carried over to next week: disk full) | `test` |
| 3 | 12/16 | Decision API design: where decisions are served, request contract, `TieBreakKey` source, current placement, claims open questions (proposed 12/16) | `docs` |
| 4 | 12/17 | Request contract and current placement in `scheduling`; ranking exposed from `scheduling`; command flags | `feat` |
| 5 | 12/19 | Scheduling metrics from the Week 7 draft; Week 10 review and regression | `feat`, `docs` |

### Day 2 — kind Validation and Benchmarks

Closes Day 1 finding 1 and gives Day 5 its baseline. Record in
`docs/e2e/week10/day2/`, on the Week 9 Day 4 cluster (control plane
without GPUs, three workers, mock exporter, `node` relabel).

| Check | Expected |
|---|---|
| Default `-telemetry-window 1m` vs `0` on a quiet cluster | Same winner; `ObservedAt` 0–15 s old with the window, equal to `takenAt` without |
| Exporter rollout (old and new Pod series overlap about 20 s) | With the window the Node stays `Included` and the decision does not move; with `0` the Week 9 Day 4 `TelemetryFailed` is reproduced |
| Exporter removed | GPU gone as fast as with instant queries (20–40 s), not after the 65 s of a bare `avg_over_time` |
| Temperature spike on the mock exporter above the limit for one scrape | `TemperatureExceeded` with the peak detail for up to 1 m, while the average stays below the limit |
| Prometheus scaled to 0 | `TelemetryUnavailable` with the failed Node count; exit 1 |
| Repeated decisions on a busy mock profile | Winner change rate, window `1m` vs `0`, compared with the Week 9 Day 5 simulation (3.1–6.2 % vs 11.6 %) |

Benchmarks (`go test -bench`, numbers in the e2e record):

| Benchmark | Measures |
|---|---|
| `BenchmarkSelect` | Engine at 8, 64, 512 candidates |
| `BenchmarkFetchNode` | Client against a test server, window 0 vs 1 m (5 vs 11 queries) |
| `BenchmarkBuild` | Snapshot of 3, 30, 100 Nodes against a test server with fixed latency |
| kind timing | Wall time of one decision with 3 GPU Nodes, window 0 vs 1 m |

Decides whether one query per metric for all Nodes is needed before
the decision API: only if a 100-Node snapshot does not fit the
command's 1 m budget with margin.

### Day 3 — Decision API Design

Document only. Questions to settle, with the input already recorded:

| # | Question | Input so far |
|---|---|---|
| 1 | Where decisions are served: the read-only command only, an HTTP endpoint on the leader, or a request custom resource | Week 8 Day 5 claims need one serialized decider on the leader (option B) |
| 2 | Request contract | Week 8 decision 1: the external API states the memory need explicitly (positive value or "none"); omitting it is an input error. Taints and tolerations belong to the request (Week 9 Day 2) |
| 3 | `TieBreakKey` source | Week 7: Pod UID, namespace/name or job ID. Proposal to decide: Pod UID when a Pod exists, otherwise a caller-supplied key |
| 4 | Current placement | Week 7 v0.2 review option 2: prefer the caller's current GPU while it stays in the top group. Measure first with the Day 2 data; the engine stays stateless (the caller passes the placement) |
| 5 | Claims (Week 8 Day 5 open questions 1–5) | Implement with the API or later; `ClaimTTL` 10 m; `InvalidClaim`; whole-GPU claims; `GPUMemoryClaim` name and scope |
| 6 | Schedule | Whether the served API and claims fit Week 11, and what that means for fault injection (planned Week 11) |

### Day 4 — Request Contract and Current Placement

Only the parts that do not depend on Day 3 question 1, so they
are useful whichever way decisions are served:

| Change | Detail |
|---|---|
| Ranking from `scheduling` | `simulation` uses the engine's ranking instead of rebuilding it (Week 7 review note); the consistency check stays as a test |
| Current placement | `Request.CurrentNode`/`CurrentGPU` (names per Day 3): kept while in the top group, otherwise the normal winner; explained in the report and log line |
| Memory need | External form states it explicitly; the internal Go API keeps `0` = not asked (Week 8 decision 1) |
| Decision command | Flags for the current placement; `-memory-request-mib` unchanged |
| Measurement | Smoothing report gains a current-placement row: flip rate with window and placement together |

### Day 5 — Metrics, Review and Regression

| Item | Detail |
|---|---|
| Metrics | `hymio_gpu_scheduling_*` from the Week 7 draft plus `top_group_size` (Week 7 v0.2 review); `NewSchedulingMetrics(reg)`, nil-safe; labels `result`, `cause`, `reason` only; registered by the decision command into its own registry and printed with `-format json`, so nothing is served before Day 3 question 1 is decided |
| `decision_duration_seconds` | Buckets from the Day 2 benchmark |
| Review | Week 10 review in this document, same format as Week 9; carried-over list for Week 11 |
| Regression | `make test`, race, `scheduling-sim` on all fixtures, `make test-e2e`, lint count against 92 |

### Not in Week 10

| Item | Why |
|---|---|
| Claims ledger and `GPUMemoryClaim` | Needs Day 3 decisions 1 and 5 and new RBAC; implementing it in Week 10 would leave no time for validation |
| Serving decisions from the manager | Same: depends on Day 3 question 1 |
| Real dcgm-exporter `node` relabel and MiB unit | Needs a real GPU Node |
| System diagrams | Needs a LaTeX toolchain |

## Day 1 — Smoothing and Query Change

Implements the design approved on 12/12 (`week9/node-snapshot.md`,
Day 5). No decision changed on the way. The kind check is still to do.

### Telemetry Client

`PrometheusClient.Window` (zero = instant queries, unchanged). With a
window W, `FetchNode` sends 11 queries per Node instead of 5:

| Reading | Query | Decision |
|---|---|---|
| Temperature | `avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_TEMP[W]))` | 1 |
| Peak temperature (new) | `max by (node, UUID) (max_over_time(DCGM_FI_DEV_GPU_TEMP[W]))` | 1a |
| Utilization | `avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_UTIL[W]))` | 1 |
| Used, reserved memory | `max by (node, UUID) (max_over_time(M[W]))` | 2 |
| Free memory | `min by (node, UUID) (min_over_time(DCGM_FI_DEV_FB_FREE[W]))` | 2 |
| `ObservedAt`, one per metric | `max by (node, UUID) (timestamp(M))` | 3 |

| Rule | Behaviour |
|---|---|
| Window format | Rendered in milliseconds (`[60000ms]`); a negative window or one that is not a whole number of milliseconds is an error before any query |
| Scrape time | Every reading is stamped with its metric's latest scrape time, not the query time; a reading without a scrape-time series is dropped (a removed exporter disappears as fast as with instant queries) |
| Grouping | `by (node, UUID)` merges series of one GPU on one Node (exporter rollout, decision 4); a UUID on two Nodes stays two series (`ConflictingGPUNode` unchanged). A duplicate after grouping is still an error |
| Node selection | Still client-side on the `node` label; PromQL is built from metric names and the window only, never from input |
| Invalid scrape time | Not finite, not positive or too large: the fetch fails (`invalid scrape time for GPU …`) |
| Error labels | `DCGM_FI_DEV_GPU_TEMP peak: …`, `DCGM_FI_DEV_GPU_TEMP timestamp: …` |

`telemetry.Sample` gains `PeakTemperatureCelsius`, set only with a
window and validated like temperature. The GPUHealthPolicy controller
(`cmd/main.go`) does not set `Window` and keeps instant queries
(decision 5).

### Filter

| Step | Change |
|---|---|
| 6 Freshness | The peak reading, when present, must also be fresh and not future-dated |
| 7 Limits | When a peak reading is present, the temperature limit applies to the peak **and** to the average. In a consistent sample the peak decides; if the readings disagree (peak below the average), the higher one decides, so the check never passes on less than the old rule |
| Score | Unchanged: always the temperature reading (the average) |

A peak reading without a temperature reading is still
`MissingTelemetry`. Fixtures and samples without a peak keep their
results (all 16 existing fixtures unchanged).

### Explanation

| Item | Change |
|---|---|
| `TemperatureExceeded` detail | `peak temperature 82 °C exceeds limit 80 °C (average 55 °C)` when only the peak is over; the old text otherwise |
| Stale or future detail | Names `peak temperature` when that reading decided |
| `RankedGPU.peakTemperatureCelsius` | JSON only, omitted without a peak; the text table is unchanged |
| Fixture field | `peakTemperatureCelsius`, optional |
| New fixture | `peak-temperature`: peak at the limit admitted, spike rejected although it would score best, sample without a peak, peak not lowering the score, inconsistent readings, stale peak, temperature reported before utilization |

### Decision Command

| Item | Behaviour |
|---|---|
| `-telemetry-window` | Default `1m` (decision 6). `0` keeps instant queries. Negative or sub-millisecond values: usage error. Must be less than `-max-telemetry-age`, checked after the request is validated and before any API call |
| Output | `telemetryWindow` in the log line and the JSON document; text starts with `Telemetry: 1m0s window` or `Telemetry: latest sample` |
| No candidates (decision 7) | When there are no candidates and at least one Node is `TelemetryFailed`, the cause is `TelemetryUnavailable` and the summary names the failed Node count. A cluster without GPU telemetry keeps `NoCandidates`. The rule lives in the command because only the snapshot knows about fetches; `simulation.Explain` is unchanged |

### Tests (Day 1)

| Test | Proves |
|---|---|
| `TestFetchNodeWindowQueries` | The 11 queries in order; values per aggregation; every reading stamped with the scrape time, not the query time |
| `TestFetchNodeWithoutWindowKeepsInstantQueries` | Zero window: the 5 plain metric queries, no peak, query-time stamps |
| `TestFetchNodeWindowDropsReadingsWithoutScrapeTime` | A GPU without scrape times is dropped; a single metric without one leaves only that reading nil |
| `TestFetchNodeWindowSelectsNode` | Series of other Nodes are ignored |
| `TestFetchNodeWindowErrors` | Negative and sub-millisecond windows send no query; failing timestamp and peak queries, negative scrape time, duplicate after grouping, invalid peak value |
| `TestFilterPeakTemperature` | Peak at the limit passes; spike rejects; average over the limit with a lower peak rejects; stale, future and invalid peak; peak without temperature; check order |
| `TestSelectPeakTemperatureDoesNotChangeScore` | Score with and without a peak is equal |
| `TestRankingPeakTemperature` | Ranking rows carry the peak, and omit it without one |
| `peak-temperature` fixture | Golden report, 200 shuffles, bias report row |
| `TestRunTelemetryWindow` | Default window sends 11 smoothed queries, `-telemetry-window 0` sends 5 instant ones; window in log, JSON and text |
| `TestRunWindowUsesScrapeTime` | A smoothed reading 90 s after its last scrape is `StaleTelemetry` at a 75 s age limit |
| `TestRunNoCandidatesCause` | All fetches failed → `TelemetryUnavailable` with the failed count; no GPU telemetry → `NoCandidates` |
| `TestRunUsageErrors` | Negative, sub-millisecond, equal-to-age and default-window-over-age cases exit 2 before any Node list |

### Regression (in `operator/`, 12/15)

| Check | Result |
|---|---|
| `make test` | Pass (controller 86.5 %, scheduling 100 %, simulation 98.8 %, snapshot 100 %, telemetry 93.5 %, mock exporter 89.8 %, scheduling-sim 89.4 %, scheduling-decision 94.8 %) |
| `go test -race -count=1 ./internal/... ./cmd/...` | Pass (controller rerun after freeing disk space; the first run could not link) |
| `go run ./cmd/scheduling-sim` on 17 fixtures | 17 PASS |
| `make lint` | Fails on 68 reported issues, all pre-existing |
| Full lint list, no per-linter cap | 92, unchanged; none in Day 1 code |

### Findings

| # | Finding | Action |
|---|---|---|
| 1 | The smoothed queries are checked only against a test server; Week 9 Day 5 checked the PromQL by hand in kind | kind validation of the decision command with the default window, including an exporter rollout and a removed exporter |
| 2 | 11 queries per Node, fetched one Node at a time, within one 5 s `FetchTimeout` per Node | Measure in the Week 10 benchmarks; one query per metric for all Nodes is the planned fix |

## Day 2 — Benchmarks (kind Validation Carried Over)

Status: **partly done 12/15** (`e2e9b69`). The kind validation did
not run: Docker Desktop could not start because the host disk was full
(`no space left on device` writing its VM log). The disk is cleaned up
next week; the kind scenarios move there unchanged and are recorded in
`docs/e2e/week10/day2/` when run.

### Mock Exporter

New variables, unset by default (constant values as before):

| Variable | Effect |
|---|---|
| `MOCK_TEMPERATURE_JITTER_CELSIUS`, `MOCK_UTILIZATION_JITTER_PERCENT` | Uniform noise in [−J, +J] per scrape (the Week 9 Day 5 noise model); utilization stays within [0, 100] |
| `MOCK_TEMPERATURE_SPIKE_CELSIUS`, `MOCK_TEMPERATURE_SPIKE_EVERY` | The spike value, without jitter, on every N-th scrape |

A negative jitter or an interval that is not a non-negative integer
stops the exporter. `TestMetricsEndpointVariation` pins noise, spike
and clamping with an injected random source;
`TestMetricsEndpointConstantByDefault` checks that no randomness is
used without jitter.

### Benchmarks

Apple M4, Go 1.27.1; full output in `docs/e2e/week10/day2/benchmarks.txt`.

| Benchmark | Result |
|---|---|
| `BenchmarkSelect`, 8 / 64 / 512 candidates (memory request, key, tolerance) | 1.6 µs / 17 µs / 167 µs per decision |
| `BenchmarkFetchNode`, 3-Node cluster, window 0 / 1 m | 0.19 ms (5 queries) / 0.41 ms (11 queries) |
| `BenchmarkBuild`, 1 ms per Prometheus request, window 0 / 1 m | 3 Nodes 20 / 45 ms; 30 Nodes 0.21 / 0.49 s; 100 Nodes 0.85 / 1.9 s |

Decision on the fetch cost: one query per metric for all Nodes is
**not needed before the decision API**. A 100-Node smoothed snapshot
takes 1.9 s against the command's 1 m budget. Snapshot time grows with
Nodes × responses (each response carries every Node), so the change
stays the fix if clusters grow by another order of magnitude.

`decision_duration_seconds` buckets for Day 5: the engine alone is
below 1 ms up to 512 candidates; a decision including the snapshot is
dominated by Prometheus (tens of milliseconds to seconds).

## Day 3 — Decision API Design

Status: **proposed 12/16, decisions pending.** Document only; no code
changes.

Goal: decide how a caller asks for a GPU recommendation outside the
read-only command, and settle the inputs the engine still lacks:
`TieBreakKey`, current placement, an explicit memory need, and
claims.

### Callers and Constraints

| Constraint | Source |
|---|---|
| The subsystem recommends; it never binds Pods | Architecture, Purpose |
| Claims require one serialized decider, on the leader | Week 8 Day 5, option B |
| The external API states the memory need: a positive value or an explicit "none"; omission is an input error. Requests in whole MiB | Week 8 Day 2 decision 1, unit rule |
| Taints are not evaluated by the snapshot; tolerations belong to the request | Week 9 Day 2 |
| The engine stays stateless and clock-free; state is passed in | Week 6 contract, Week 8 Day 5 |
| Decisions are explained with the same report as fixtures and the command | Week 9 Day 3 |
| Telemetry failures do not become reconcile retry storms | CLAUDE.md, controller rules |

Expected callers: a person or script (today's command), a workload
controller or admission step that wants a Node before creating a Pod,
and later a scheduler integration. None of them exist in this
repository yet.

### Question 1 — Where Decisions Are Served

| Option | For | Against |
|---|---|---|
| A. Read-only command only | Exists; no new surface | No claims (no shared state), no audit, nothing a controller can call |
| B. HTTP endpoint on the leader (`POST /v1alpha1/decisions`) | Synchronous, low latency | New network surface: TLS, authentication (TokenReview) and authorization (SubjectAccessReview) to build; non-leaders must redirect or refuse; no record of past decisions |
| **C. Namespaced custom resource `GPUPlacementRequest`** | Kubernetes RBAC, audit and `kubectl`; the leader's reconcile serializes decisions; result in `status` with conditions, like `GPUHealthPolicy`; claims can live in the same object (question 5) | Asynchronous (watch and reconcile, about 0.1–1 s); one write per decision; finished requests must be cleaned up |
| D. Scheduler extender or framework plugin | Native placement path | Binds or filters real Pods: outside "recommend only"; large scope |

**Proposal: C.** Its costs (latency, one write) are small next to the
1.9 s snapshot at 100 Nodes, and it reuses the controller patterns the
repository already follows (status patch with optimistic lock,
conditions, `IsNotFound` cleanup, metrics). B can be added later as a
thin front end creating the same object.

### Question 2 — Request Contract

Proposed `GPUPlacementRequest.spec`, immutable after creation (a
changed request is a new object):

| Field | Type | Rule |
|---|---|---|
| `memoryRequestMiB` | integer, **required**, ≥ 0 | Explicit need. `0` is the explicit "no memory requirement"; an omitted field is rejected by the API server. Whole MiB, so no rounding rule is needed |
| `maxTemperatureCelsius` | integer, default 80, [1, 120] | As `scheduling.Request` |
| `maxUtilizationPercent` | integer, default 90, [1, 100] | As above |
| `maxTelemetryAge` | duration, default `2m` | Must exceed the controller's telemetry window |
| `scoreTolerance` | number, default 0 | Needs a tie-break key (question 3 always provides one) |
| `tieBreakKey` | string, optional | Question 3 |
| `currentPlacement` | `{nodeName, gpuUUID}`, optional | Question 4 |
| `tolerations` | `[]corev1.Toleration`, optional | Nodes with an untolerated `NoSchedule` or `NoExecute` taint become a new snapshot state `Untolerated`, not fetched. Without this a recommendation can name a Node the workload cannot run on |

`status`: `observedGeneration`, condition `Decided` (reasons
`Selected`, `NoEligibleGPU`, `InvalidRequest`), `selectedNode`,
`selectedGPU`, `score`, `evaluatedAt`, `summary`, `noSelectionCause`,
reason counts and Node state counts. The per-GPU ranking and
rejections are not stored: they grow with the cluster. They go to the
decision log line and the controller log.

A request is decided **once**. Telemetry failure is a decision
(`NoEligibleGPU`, `TelemetryUnavailable`), not an error to retry; the
caller creates a new request to try again. Finished requests are
deleted after `ttlSecondsAfterDecided` (default 3600), like Jobs.

### Question 3 — `TieBreakKey` Source

| Option | Effect |
|---|---|
| **`spec.tieBreakKey` when set, else the request's `metadata.uid`** | Every request has a key, so tolerance is always allowed; a caller that retries for the same workload passes a stable key (for example a Pod UID or `namespace/name`) to get the same answer |
| Pod UID only | Requires a Pod to exist before the decision, which defeats asking before creating it |
| `namespace/name` of the request | Names are reused after deletion, so unrelated requests share hashes |

**Proposal: the first.** The key is the claim `Owner` (Week 8 Day 5).

### Question 4 — Current Placement

Use: a workload already placed asks again (a periodic check, or a
retry before binding). Today any noise can move it to an equally good
GPU (Week 7 bias review; Week 9 Day 5 simulation: 3.1–6.2 % winner
changes with a 1 m window).

| Option | Rule |
|---|---|
| **Prefer inside the top group** | If the current GPU is eligible and in the top group (`score ≥ best − scoreTolerance`), it is selected; otherwise the normal winner. No new parameter; with tolerance 0 it only wins exact ties |
| Separate stickiness margin | Current GPU kept while `score ≥ best − stickiness`; a second knob next to tolerance |
| None | Callers compare decisions themselves |

**Proposal: prefer inside the top group** (the Week 7 review option),
implemented in `scheduling` on Day 4 as an input, keeping the engine
stateless. The current GPU passes every Filter check like any other;
an ineligible current GPU is never kept. Day 4 adds the measurement
(flip rate with window and placement together); a separate margin is
reconsidered only if that rate stays high.

### Question 5 — Claims (Week 8 Day 5 Open Questions)

| # | Week 8 question | Proposal |
|---|---|---|
| 1 | Implement with the decision API in Week 10? | **No: Week 11**, together with the controller for `GPUPlacementRequest`. Claims without a served API have no caller |
| 2 | `ClaimTTL` 10 minutes? | Yes, as a manager flag |
| 3 | `InvalidClaim` reason or engine error? | `InvalidClaim` per candidate: one bad value must not block every decision |
| 4 | Claim a whole GPU when memory is 0? | Not now. `memoryRequestMiB: 0` is an explicit "none" and claims nothing |
| 5 | Cluster-scoped `GPUMemoryClaim`? | **Changed: no separate resource.** The claim is part of the request's `status` (`claim: {nodeName, gpuUUID, memoryMiB, expiresAt}`). Deleting the request releases it; the ledger is a list of requests with unexpired claims, rebuilt on leader start. One resource and one RBAC rule fewer, and no orphaned claims (a cluster-scoped claim cannot be owned by a namespaced request) |

Atomicity stays as designed in Week 8: the leader takes the ledger
lock, builds the snapshot with `ClaimedMiB`, selects, and writes the
status with the claim before releasing the lock. If the status write
fails, the decision is not visible and nothing is claimed.

### Question 6 — Schedule

| Week | Proposal |
|---|---|
| 10 (Days 4–5, unchanged) | Request contract and current placement in `scheduling`, command flags, metrics in the command; Day 2 kind run when the disk is free |
| 11 | `GPUPlacementRequest` CRD and controller (leader only), tolerations in the snapshot, claims in status, envtest and kind validation |
| 12 | Fault injection and degraded modes (planned for Week 11) |

### Decisions Needed

| # | Question | Proposal |
|---|---|---|
| 1 | Where decisions are served | Namespaced `GPUPlacementRequest` custom resource (option C) |
| 2 | Request contract | Spec above; `memoryRequestMiB` required; decided once; tolerations included |
| 3 | `TieBreakKey` | `spec.tieBreakKey`, else `metadata.uid` |
| 4 | Current placement | Preferred inside the top group; no new parameter |
| 5 | Claims | Week 11, in the request status, not a separate resource; TTL 10 m; `InvalidClaim` |
| 6 | Schedule | CRD, controller and claims in Week 11; fault injection to Week 12 |
