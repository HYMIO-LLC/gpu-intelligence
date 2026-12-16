# Week 10 — Smoothing and Decision API

## Schedule

| Day | Date | Work |
|---|---|---|
| 1 | 12/15 | Smoothing and query change (Week 9 Day 5 decisions 1–7) in the telemetry client, Filter, explanation and decision command |

Still open for Week 10 (roadmap in `scheduling-architecture.md`), not
yet scheduled: kind validation of the smoothed queries, decision API,
`TieBreakKey` source, optional current placement, metrics from the
Week 7 draft, benchmarks (including one query per metric for all
Nodes), reservation (Week 8 Day 5 design).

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
