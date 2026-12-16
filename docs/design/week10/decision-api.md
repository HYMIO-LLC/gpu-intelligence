# Week 10 — Smoothing and Decision API

## Schedule

Status: Day 1 done one day late (planned 12/14, committed 12/15); Days 2–5 **approved 12/15**. Dates follow the calendar week, as in Week 9 (Monday to Thursday, then Saturday).

| Day | Date | Work | Commit type |
|---|---|---|---|
| 1 | 12/14 | Smoothing and query change (Week 9 Day 5 decisions 1–7) in the telemetry client, Filter, explanation and decision command (done 12/15, `875b588`) | `feat` |
| 2 | 12/15 | kind validation of smoothing; fetch-cost and engine benchmarks as a baseline | `test` |
| 3 | 12/16 | Decision API design: where decisions are served, request contract, `TieBreakKey` source, current placement, claims open questions | `docs` |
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
