# Week 8 — GPU Capacity Model and Admission

## Schedule

| Day | Date | Work |
|---|---|---|
| 1 | 11/30 | Scheduling v0.2: comfort band, keyed tie-break, score tolerance, `Rank` |
| 2 | 12/1 | Capacity model: units, sources, fail-closed rules (design) |
| 3 | 12/2 | Telemetry and mock exporter: free and reserved memory, compatibility tests |
| 4 | 12/3 | Filter: single-GPU memory request and rejection reasons |
| 5 | 12/4 | Reservation and double-allocation design (document only); review and regression |

## Day 1 — Scheduling v0.2

Implemented as designed in
`docs/design/week7/scheduling-v0.2-design.md`, with the four open
questions decided:

- A tolerance without a key is rejected.
- The 20 °C band is an exported constant.
- The tolerance maximum is 10 points.
- v0.2 takes Day 1.

Code:

| Package | Change |
|---|---|
| `internal/scheduling` | `Request.TieBreakKey`, `Request.ScoreTolerance`, `MaxScoreTolerance`, `TemperatureComfortBandCelsius`, `Rank`, `Ranked`; `Select` uses `Rank` |
| `internal/simulation` | Runner uses `Rank`; `TopGroup` replaces `TiedWithPrevious`; fixture request fields; log keys `topGroup`, `scoreTolerance`, `tieBreakKeySet` |
| Fixtures | Scores recomputed; winners unchanged; added `comfort-band`, `keyed-tie`, `tolerance-lower-score` |

Results:

- Idle clusters: with a key per workload each Node wins 22–27 %
  (v0.1: 58.4 % for node-a), and tolerance 2 stops flapping.
- Busy clusters: flapping rises from 8.4 % to 11.6 % and no tolerance
  in 0–3 halves it. This stays open; see "Open finding" in the v0.2
  design. The default tolerance stays 0.

Verification (in `operator/`):

```sh
go test -race -cover ./internal/scheduling/... ./internal/simulation/... ./cmd/scheduling-sim/...
go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
make test
make lint
```

| Check | Result |
|---|---|
| `internal/scheduling` | Pass, 100 % statements |
| `internal/simulation` | Pass, 98.6 % statements |
| `cmd/scheduling-sim` | Pass, 89.4 % statements |
| Race detector | Clean |
| `make test` | Pass |
| `make lint` | 72 issues, all pre-existing; none in changed code |

## Day 2 — Capacity Model Design

Status: **design approved 12/2; implemented on Day 3 (telemetry) and
Day 4 (Filter).** No code changes on Day 2.

### Goal and Non-Goals

Goal: a single-GPU workload can state how much GPU memory it needs,
and a GPU is eligible only when telemetry shows at least that much
free memory. Unknown capacity is never treated as enough.

Non-goals for v0.2:

- No reservation. Two decisions made before the next scrape can both
  pick the same free memory (Day 5 design).
- No memory term in `Score`; memory admits or rejects, it does not
  rank. Bin packing is not attempted.
- No MIG instances, multi-GPU requests or shared-GPU accounting.
- No capacity figures from Kubernetes Node labels or allocatable
  resources (Week 9 may use them as a cross-check only).

### Unit

All memory quantities are **MiB (2^20 bytes)**, stored as `float64`
like every other `telemetry.Reading`. Field and constant names end in
`MiB`.

The dcgm-exporter counter descriptions say "in MiB"; the DCGM field
reference says "MB" for the same fields. v0.2 treats both as MiB,
which matches `nvidia-smi` output. This must be confirmed against a
real GPU in Week 9; until then all numbers come from the mock
exporter and fixtures.

Values from other units are converted with fail-closed rounding:

| Quantity | Rounding | Reason |
|---|---|---|
| Requested memory (e.g. a Kubernetes quantity in bytes) | Up to the next MiB | Never ask for less than needed |
| Free memory from a source in bytes | Down to the MiB | Never claim more than exists |

v0.2 has no such conversion in code; the rule binds the Week 10
decision API.

### Quantities and Sources

| Quantity | Meaning | v0.2 source | Required for admission |
|---|---|---|---|
| Used | Framebuffer memory held by running processes | `DCGM_FI_DEV_FB_USED` (existing `Sample.MemoryUsedMiB`) | No |
| Free | Framebuffer memory not used and not reserved | `DCGM_FI_DEV_FB_FREE` (new `Sample.MemoryFreeMiB`) | **Yes** |
| Reserved (driver) | Framebuffer memory held by the driver and firmware, never usable by workloads | `DCGM_FI_DEV_FB_RESERVED` (new `Sample.MemoryReservedMiB`) | No |
| Total | Physical framebuffer size | Derived: Used + Free + Reserved | No |
| Claimed (scheduler) | Memory promised to earlier decisions that telemetry does not show yet | None; v0.2 makes no claims, so it is 0 by construction | No |
| Requested | Memory the workload needs | New `Request.MemoryRequestMiB` | — |

Notes on the choices:

- `FB_FREE`, `FB_USED` and `FB_RESERVED` are enabled in the default
  dcgm-exporter counter file; `DCGM_FI_DEV_FB_TOTAL` is not. Deriving
  Total from the three default fields avoids a dependency on a
  non-default counter. DCGM defines memory usage as
  Used / (Total − Reserved), which is consistent with
  Total = Used + Free + Reserved.
- Admission uses Free directly, not Total − Used. Total − Used
  ignores driver-reserved memory and would overstate capacity.
- "Reserved" has two meanings in this project. In telemetry it is the
  driver-reserved memory above. Memory set aside by the scheduler for
  pending decisions is called **Claimed** to keep the two apart; it
  belongs to the Day 5 reservation design.
- Used and Reserved are not required, so a missing or stale Used
  reading does not reject a GPU whose Free reading is valid and
  fresh. They are reported for explanation (Total in the text
  report) when all three are present at admission time.
- Free memory is what the GPU has now. Memory a process allocates
  lazily (for example a framework cache that grows after start) and
  workloads that are placed but not yet running are not visible.
  The Day 5 design covers this gap; v0.2 states it as a limitation.

### Admission Rule

```
AvailableMiB = FreeMiB − ClaimedMiB        (ClaimedMiB = 0 in v0.2)
eligible     ⇔ AvailableMiB ≥ MemoryRequestMiB
```

- Equality passes: a request exactly equal to free memory is
  admitted, matching the existing limit checks.
- Values are compared exactly. DCGM reports whole MiB, and integers
  up to 2^53 are exact in `float64`, so no rounding grid is needed.
- `MemoryRequestMiB = 0` means the workload states no memory need and
  the capacity check is skipped. Every existing caller and fixture
  keeps its current result. A request of 0 is not a claim that the
  workload needs no memory; it means the caller did not ask for the
  check.

### Request Validation

`Request.Validate` gains one rule (wrapping `ErrInvalidRequest`):

| Field | Accepted | Rejected |
|---|---|---|
| `MemoryRequestMiB` | Finite, within [0, `MaxMemoryRequestMiB`] | NaN, ±Inf, negative, above maximum |

`MaxMemoryRequestMiB = 1 << 20` (1 TiB). It is an input sanity bound,
not a claim about any GPU model; it rejects obvious unit mistakes
(bytes passed as MiB).

### Telemetry Validation

`telemetry.Sample.Validate` treats the two new readings like
`MemoryUsedMiB`: optional, finite, ≥ 0, non-zero timestamp. No
cross-field rule (for example Used + Free + Reserved = some Total) is
added, because there is no independent Total to compare with.

Like today, an invalid value on one GPU makes `FetchNode` fail for
the whole Node. Adding two metrics therefore adds two more ways for a
Node fetch to fail; Day 3 tests cover this explicitly.

### Filter Order and Reasons

The memory checks run after all existing checks, only when
`MemoryRequestMiB > 0`. Existing rejections keep their reasons: a GPU
that is too hot and has unknown capacity is still
`TemperatureExceeded`.

| Step | Check | Reason |
|---|---|---|
| 1–6 | Unchanged (identity, duplicate, required readings, validity, freshness, limits) | Unchanged |
| 7 | Free reading present | `UnknownMemoryCapacity` (new) |
| 8 | Free reading not future-dated | `FutureTelemetry` |
| 9 | Free reading not older than `MaxTelemetryAge` | `StaleTelemetry` |
| 10 | Free ≥ `MemoryRequestMiB` | `InsufficientMemory` (new) |

Validity of the Free reading is already covered by step 4. Missing
Free gets its own reason instead of `MissingTelemetry` so that the
report says which part of the data is unknown. Stale and future Free
readings reuse the existing reasons; the report line names the GPU,
and the fixture note names the reading.

This closes the known gap "memory reading freshness not checked" for
the reading that matters. A stale Used reading is still ignored,
because Used does not decide admission.

### Health Evaluation

`telemetry.Evaluator` and the `GPUHealthPolicy` controller do not use
memory. The new readings do not change health state, conditions or
alert rules.

### Compatibility

| Area | Day 3 / Day 4 change | Compatibility |
|---|---|---|
| `telemetry.Sample` | Add `MemoryFreeMiB`, `MemoryReservedMiB` (`*Reading`) | Additive; nil means unavailable |
| `PrometheusClient.FetchNode` | Query `DCGM_FI_DEV_FB_FREE`, `DCGM_FI_DEV_FB_RESERVED` | An absent series leaves the reading nil; a query error fails the Node as for other metrics |
| Mock exporter | Emit free and reserved memory; environment switch to omit them | Default output keeps the existing three metrics' values |
| `scheduling.Request` | Add `MemoryRequestMiB`, default 0 | Zero value keeps v0.2 behaviour |
| Filter reasons | Add `UnknownMemoryCapacity`, `InsufficientMemory` | Existing reasons and order unchanged |
| Fixtures | Optional `memoryRequestMiB`, `memoryFreeMiB`, `memoryReservedMiB` | Existing 14 fixtures unchanged |
| Decision log | Add `memoryRequestMiB` | Log line limit re-checked (16 keys today) |

### Test Plan (Days 3–4)

| Case | Expected |
|---|---|
| Request 0, any memory readings | Same result as v0.2 on all fixtures |
| Request > 0, Free missing | `UnknownMemoryCapacity` |
| Free equal to request | Eligible |
| Free one MiB below request | `InsufficientMemory` |
| Free future-dated / older than `MaxTelemetryAge` | `FutureTelemetry` / `StaleTelemetry` |
| Used stale, Free fresh | Eligible (Used ignored) |
| Hot GPU with Free missing | `TemperatureExceeded` (order preserved) |
| Request NaN, ±Inf, negative, above 1 TiB | `ErrInvalidRequest` |
| Free or Reserved negative, NaN or Inf in `FetchNode` | Node fetch error |
| Prometheus without the new series | Readings nil, no error |
| Mock exporter with free/reserved omitted | Series absent from `/metrics` |
| Shuffled input with a memory request | Identical Decision |

### Decisions (12/2)

| # | Question | Decision |
|---|---|---|
| 1 | `MemoryRequestMiB = 0` disables the check | Kept for the internal Go API, consistent with an empty `TieBreakKey` keeping the old order, so existing callers and fixtures are unchanged. The Week 10 external API requires the memory need to be stated: a positive value or an explicit "no memory requirement". Omitting it is an input error |
| 2 | Fixed headroom subtracted from Free | None in v0.2. A percentage has no measured basis and does not address the cause, two decisions taking the same free memory before the next scrape; that is the Day 5 reservation design. A workload that wants a margin requests more memory. A per-request headroom may be added later instead of a global percentage |
| 3 | Check Used + Free + Reserved against `DCGM_FI_DEV_FB_TOTAL` | Not in v0.2. `FB_TOTAL` is not a default counter and exact equality is unverified. Revisited in Week 9 with real GPU data; if added, a mismatch is logged or alerted and never rejects a GPU, because admission depends on Free only |

## Day 3 — Telemetry and Mock Exporter

Implements the telemetry side of the Day 2 design. The Filter check
and `Request.MemoryRequestMiB` follow on Day 4, so scheduling
decisions do not change on Day 3.

Code:

| Area | Change |
|---|---|
| `telemetry.Sample` | `MemoryFreeMiB`, `MemoryReservedMiB` (`*Reading`); `Validate` applies the `MemoryUsedMiB` rules (finite, ≥ 0, non-zero timestamp) |
| `PrometheusClient.FetchNode` | Queries `DCGM_FI_DEV_FB_FREE` and `DCGM_FI_DEV_FB_RESERVED` after the existing three metrics, five queries under the same `FetchTimeout`. Metric names are exported constants (`MetricMemoryFree`, …) |
| Mock exporter | Serves free 19968 MiB and reserved 512 MiB by default (4096 used + 19968 free + 512 reserved = 24576 MiB). `MOCK_OMIT_MEMORY_CAPACITY=true` drops both series; a value `strconv.ParseBool` rejects stops the exporter at start. Each gauge is written through one checked write |
| Fixtures | Optional `memoryFreeMiB`, `memoryReservedMiB` readings with the same age/observedAt rules; passed to candidates unchanged. `memoryRequestMiB` is added on Day 4 |
| `scheduling.Filter` | Code unchanged. Invalid free or reserved readings are rejected by the existing validity step as `InvalidTelemetry`; doc comment updated |

The three existing series keep their names, labels, values and
order in the mock exporter output, so the Week 5 alert rules and the
`GPUHealthPolicy` controller see the same data.

Compatibility tests:

| Case | Test | Result |
|---|---|---|
| Prometheus without the new series | `TestPrometheusClientMemoryCapacityAbsent` | Readings nil, existing readings unaffected, no error |
| Only one of free / reserved present | same | Present one set, other nil |
| GPU reporting only free memory | `TestPrometheusClientMemoryCapacityOnlyGPU` | Sample with only `MemoryFreeMiB` |
| Free or reserved negative, NaN, ±Inf | `TestPrometheusClientMemoryCapacityInvalidValue` | Node fetch error, no samples |
| Query error on either new metric | `TestPrometheusClientMemoryCapacityQueryError` | Node fetch error naming the metric |
| Zero free / reserved | `TestPrometheusClientMemoryCapacityZero` | Valid readings of 0 |
| Sample validation of the new fields | `TestSampleValidate` | Negative, NaN, Inf and zero-timestamp rejected; 0 accepted |
| Mock exporter default and omit switch | `TestMetricsEndpointMemoryCapacity`, `TestParseOmitMemoryCapacity` | Series present / absent; existing series unchanged |
| Invalid free / reserved in Filter | `TestFilterSingleCandidate` | `InvalidTelemetry` |
| Stale, future-dated or zero free memory, no memory request | `TestSelectMemoryCapacityReadingsKeepDecision` | Same Decision and `Rank` scores as without the readings |
| Fixture parsing | `TestParseInvalid`, `TestCandidates` | Missing value / timestamp rejected; readings converted |

Existing tests updated for the two extra queries: the
`FetchNode` happy-path and multi-GPU servers now answer the new
metrics, and the query count in `TestPrometheusFetchNodeWithinBudget`
is 5.

Behaviour change to note: a Node whose exporter reports an invalid
free or reserved value now fails `FetchNode` as a whole, as already
happens for the existing metrics. With a real dcgm-exporter this is
expected to be rare (the counters are whole MiB), and it is the
fail-closed direction.

Verification (in `operator/`):

```sh
go test -race ./internal/telemetry/... ./internal/scheduling/... ./internal/simulation/... ./cmd/mock-dcgm-exporter/
go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
make test
make lint
bin/golangci-lint run --new-from-rev=fddff58 ./...
```

| Check | Result |
|---|---|
| `internal/telemetry` | Pass, 91.6 % statements |
| `internal/scheduling` | Pass, 100 % statements |
| `internal/simulation` | Pass, 98.6 % statements |
| `cmd/mock-dcgm-exporter` | Pass |
| Race detector | Clean |
| Simulation output on the 14 fixtures | Identical to Day 2 |
| `make test` | Pass |
| `make lint` | 68 issues, all pre-existing (72 before; the exporter rewrite removed 4 `errcheck`); 0 new |
| Mock exporter run locally | Default serves five series; `MOCK_OMIT_MEMORY_CAPACITY=true` serves three; `ture` exits with an error |

Not done on Day 3: a kind run with the new series scraped by
Prometheus. The Week 9 read-only demo covers it together with the
Filter check.

## Day 4 — Filter Memory Check

Implements the admission rule, request validation, filter order and
reasons from the Day 2 design without deviation. Decisions taken
during implementation, where the design left the detail open, are
listed under "Choices".

Code:

| Area | Change |
|---|---|
| `scheduling.Request` | `MemoryRequestMiB` (default 0 = check skipped) |
| `Request.Validate` | `MemoryRequestMiB` finite and within [0, `MaxMemoryRequestMiB`]; `MaxMemoryRequestMiB = 1 << 20` (1 TiB). Errors wrap `ErrInvalidRequest` |
| Reasons | `UnknownMemoryCapacity`, `InsufficientMemory`, after the existing eight |
| `Filter` | Steps 7–10 only when `MemoryRequestMiB > 0`: Free present, not future-dated, not older than `MaxTelemetryAge`, Free ≥ request. Used and Reserved never decide |
| Fixtures | Optional `request.memoryRequestMiB`; new `memory-capacity` and `memory-exhausted` |
| Report | Request line shows `memory N MiB`; Eligible table gets a `FREE MiB` column and `RankedGPU.memoryFreeMiB` is set only when memory was requested; detail strings for the new reasons and for stale / future free memory |
| Decision log | `memoryRequestMiB` on every line |

Choices:

| Question | Choice | Reason |
|---|---|---|
| No-selection cause for the new reasons | `InsufficientMemory` counts as `LimitsExceeded`; `UnknownMemoryCapacity` as `TelemetryUnavailable` | Insufficient memory is measured, trusted data and needs capacity; unknown capacity is a data problem and needs the exporter fixed |
| Total memory in the report | Only in the `InsufficientMemory` detail, and only when Used and Reserved are both present | Explains the shortfall; Total never decides admission |
| Free memory in the report | Only when memory was requested | Existing reports and goldens stay unchanged; the value shown is the one that admitted the GPU |
| Log key | `memoryRequestMiB` always present, 0 when not requested | Same key set on every line; per-GPU memory is not logged, so the line stays bounded. Bound raised from 16 to 17 keys |
| Capacity guard test | `TestNoCapacityOutput` (Week 7) becomes `TestCapacityOutputLimited` | Only `RankedGPU.MemoryFreeMiB` and `memoryRequestMiB` may name memory; Used values still never appear in any output |

Fixture `memory-capacity` (request 8192 MiB) selects
`mem-node-2/GPU-0` (86.0) and covers, one GPU each: free equal to the
request (eligible, 79.0), one MiB short, free missing, free stale,
free future-dated, stale Used with fresh Free (eligible), 80 GiB free
but busier (eligible, 58.0: memory does not raise the score), hot
with Free missing (`TemperatureExceeded`), busy with too little
memory (`UtilizationExceeded`), and negative Free
(`InvalidTelemetry`). Scores were checked by hand:
0.7 × (100 − util) + 0.3 × 100 at full temperature headroom.

Fixture `memory-exhausted` (request 40960 MiB) has three GPUs with
trusted data and too little memory; the result is no selection with
cause `LimitsExceeded`.

Test plan coverage (Day 2 table):

| Case | Test | Result |
|---|---|---|
| Request 0, any memory readings | `TestFilterMemoryRequestZeroSkipsCheck`, Day 3 `TestSelectMemoryCapacityReadingsKeepDecision`, 14 existing fixtures and goldens | Unchanged |
| Request > 0, Free missing | `TestFilterMemoryRequest`, `memory-capacity` | `UnknownMemoryCapacity` |
| Free equal to request | same | Eligible |
| Free one MiB below request (and 1e-9 below, and 0) | same | `InsufficientMemory` |
| Free future-dated / older than `MaxTelemetryAge` / at the limit | same | `FutureTelemetry` / `StaleTelemetry` / eligible |
| Used or Reserved stale, Free fresh | same | Eligible |
| Hot GPU with Free missing; busy GPU with too little memory; stale temperature with Free missing | same | `TemperatureExceeded`; `UtilizationExceeded`; `StaleTelemetry` |
| Request NaN, ±Inf, negative, above 1 TiB, bytes passed as MiB | `TestRequestValidate` | `ErrInvalidRequest` |
| Free or Reserved negative, NaN or Inf | Day 3 telemetry tests, `TestFilterMemoryRequest` | Fetch error / `InvalidTelemetry` |
| Memory does not change the score | `TestSelectMemoryRequestDoesNotChangeScore`, `memory-capacity` | Winner by score, not by free memory |
| Shuffled input with a memory request | `TestSelectMemoryRequestInputOrderIndependent`, bundled-fixture order tests | Identical Decision |
| Report details and causes | `TestRejectionDetailMemory`, `TestNoSelectionCause`, `TestLogValues`, goldens | As listed above |

Verification (in `operator/`):

```sh
go test -race ./internal/scheduling/... ./internal/simulation/... ./cmd/scheduling-sim/
go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
make test
make lint
bin/golangci-lint run --new-from-rev=79fc2b0 ./...
```

| Check | Result |
|---|---|
| `internal/scheduling` | Pass, 100 % statements |
| `internal/simulation` | Pass, 98.7 % statements |
| `cmd/scheduling-sim` | Pass, 89.4 % statements |
| Race detector | Clean |
| 16 bundled fixtures | All expectations pass; the 14 existing goldens unchanged |
| `bias-stability.txt` | Only a new `memory-capacity` row in the margin table |
| `make test` | Pass |
| `make lint` | 68 issues, all pre-existing; 0 new |

Open for Day 5: free memory is a snapshot. Two decisions made before
the next scrape can both be admitted against the same free memory;
the reservation design addresses this.
