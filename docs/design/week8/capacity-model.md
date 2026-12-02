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

Status: **design approved 12/2, not implemented.** Day 3 adds the telemetry fields,
Day 4 the Filter check. No code changes on Day 2.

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
