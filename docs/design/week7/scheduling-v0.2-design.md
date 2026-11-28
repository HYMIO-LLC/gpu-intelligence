# Scheduling Engine v0.2 — Scoring and Tie-Break Design

Status: **design approved 11/27, not implemented.** Implementation is
planned for Week 8. Until then the code follows the v0.1 contract in
`docs/design/week6/scheduling-foundation.md`.

## Motivation

The Week 7 Day 5 review (`docs/design/week7/simulation-fixtures.md`,
"Bias and Stability Review") measured three problems in v0.1:

| # | Problem | Evidence |
|---|---|---|
| 1 | Temperature barely matters below the limit, then is a cliff | 79 °C / 0 % (70.375) beats 40 °C / 21 % (70.300); 80.1 °C is rejected |
| 2 | Lexical tie-break concentrates load on idle clusters | 88 % of idle decisions tie; node-a wins 58.4 %, node-d 5.0 % |
| 3 | Decisions flap between scrapes | Winner changes after one scrape of noise: 8.4 % busy, 65.5 % idle |

Approved approach (11/27):

1. Temperature comfort band.
2. Tie-break by hash of a request key.
3. Configurable score tolerance.

Problems 2 and 3 are solved together. A tolerance creates more ties,
so it only helps once ties are spread instead of always going to the
same Node.

## Non-Goals

- No capacity, memory or reservation logic (Week 8 capacity model).
- No state in the engine: no history, no hysteresis, no round-robin.
- No change to Filter, rejection reasons or their order.
- No Kubernetes integration (Week 9).

## Change 1: Temperature Comfort Band

### Formula

```
band     = min(TemperatureComfortBandCelsius, maxTemp)     // 20 °C
headroom = clamp(100 × (maxTemp − temp) / band, 0, 100)
score    = 0.7 × (100 − utilization) + 0.3 × headroom      // rounded to 1e-6
```

v0.1 divided by `maxTemp` instead of `band`. Weights, clamping,
rounding and the `Score(temp, util, maxTemp)` signature are unchanged.

Meaning: a GPU at least 20 °C below the limit gets full temperature
credit. In the last 20 °C before the limit, credit falls linearly to
0. 40 °C and 55 °C are both "safe" and score the same; 75 °C is
penalised far more than before.

With `maxTemp = 80`:

| Temp °C | Util % | v0.1 | v0.2 |
|---|---|---|---|
| 40 | 21 | 70.300 | **85.300** |
| 79 | 0 | **70.375** | 71.500 |
| 80 | 0 | 70.000 | 70.000 |
| 70 | 0 | 73.750 | 85.000 |
| 60 | 0 | 77.500 | 100.000 |
| 60 | 50 | 42.500 | 65.000 |
| 40 | 20 | 71.000 | 86.000 |

Slope near the limit: 1 °C = 1.5 points = 2.14 % utilization
(v0.1: 0.375 points = 0.54 %).

The jump at the limit becomes small: 80 °C scores at most 70 (idle),
and every GPU near the limit already scores low, so being rejected at
80.1 °C no longer removes an otherwise top-ranked GPU.

### Constant

`TemperatureComfortBandCelsius = 20`, exported from `scheduling`.
Not a Request field: the value should be validated with real
workloads first, and per-GPU-model limits are out of scope.

### Impact on bundled fixtures (preview, computed outside the engine)

All 11 fixtures keep the same winner; only scores change.

| Fixture | v0.1 winner score | v0.2 winner score | v0.2 margin |
|---|---|---|---|
| `hotspot-rack` | 71.000 | 86.000 | 3.500 |
| `coldspot-bad-data` | 55.250 | 75.500 | 3.500 |
| `conflicting-samples` | 71.000 | 86.000 | 3.500 |
| `telemetry-gaps` | 81.000 | 93.000 | 11.500 |
| `single-node` | 50.500 | 68.500 | 1.400 |
| `lexical-tie` | 71.000 (3-way tie) | 86.000 (3-way tie) | 0 |

In `hotspot-rack`, `GPU-a2-2` (79 °C, failed rack) drops from rank 7
to rank 10, behind every cooler rack-B GPU. Two new exact ties appear
(79.000 and 75.500): the band makes ties more common, which Change 2
handles.

## Change 2: Tie-Break by Request Key

### API

```go
type Request struct {
	MaxTemperatureCelsius float64
	MaxUtilizationPercent float64
	MaxTelemetryAge       time.Duration

	// TieBreakKey identifies the workload being placed, e.g. a Pod
	// UID. Equal keys give equal decisions; different keys spread
	// across tied GPUs. Empty keeps the v0.1 NodeName/GPUUUID order.
	TieBreakKey string

	// ScoreTolerance: see Change 3.
	ScoreTolerance float64
}
```

### Order

Among tied candidates:

1. If `TieBreakKey` is non-empty: `h = FNV-1a 64(key ‖ 0x00 ‖ NodeName ‖ 0x00 ‖ GPUUUID)`,
   ascending.
2. NodeName ascending.
3. GPUUUID ascending.

Steps 2–3 resolve hash collisions and keep the v0.1 order when the key
is empty.

Properties:

- Deterministic: same candidates, request and time give the same
  decision, regardless of input order. Hashing uses only the key and
  the GPU identity, never input position.
- Different keys order tied GPUs independently, so over many
  workloads each tied GPU wins about equally often.
- Not cryptographic. A caller could pick a key to target a GPU, but
  could only choose among GPUs that already tie; it cannot bypass
  Filter or scoring.
- Stable across platforms and Go versions (FNV-1a is fixed by
  `hash/fnv`).

Where the key comes from (Pod UID, namespace/name, job ID) is decided
with the Week 10 decision API.

## Change 3: Score Tolerance

### Semantics

`ScoreTolerance` is in score points, valid in `[0, 10]`; NaN and Inf
are invalid. Default `0`.

```
best     = highest score among eligible GPUs
topGroup = eligible GPUs with score ≥ best − ScoreTolerance
winner   = first of topGroup in tie-break order (Change 2)
```

- Tolerance 0: `topGroup` is exactly the GPUs tied at `best`, which
  is the v0.1 behavior.
- `Decision.Score` is the winner's own score. It can be up to
  `ScoreTolerance` below `best`. This is the intended trade:
  stability over picking the last fraction of a point.
- The group is defined relative to the single best score, not by
  comparing pairs, so it is well defined and order-independent.

### Why it reduces flapping

With a key, the winner keeps winning as long as it stays inside
`topGroup` and no GPU that comes earlier in its hash order enters it.
Noise smaller than the tolerance moves scores inside the group without
changing the winner. In v0.1 any noise that changed the order of the
top two changed the winner.

### Tolerance without a key

A tolerance with an empty key makes more GPUs tie and then always
picks the alphabetically first, making Problem 2 worse.

Proposed: `Request.Validate()` rejects `ScoreTolerance > 0` with an
empty `TieBreakKey` (wrapping `ErrInvalidRequest`). Still open for
review (see Open Questions); the alternative is to allow it and
document the risk.

### Choosing a value

The default stays 0 so existing callers see no tolerance effect.
A recommended operating value is chosen in Week 8 by extending
`analysis_test.go` (see Validation Plan). Estimates are not quoted
here because they have not been measured.

## Change 4: Ranking API in `scheduling`

The Week 7 runner rebuilds the engine's ordering. With tolerance and
hashing that duplication becomes risky, so the ordering moves into
`scheduling` and both use it.

```go
// Ranked is an eligible candidate in preference order.
type Ranked struct {
	Candidate Candidate
	Score     float64
	TopGroup  bool // within ScoreTolerance of the best score
}

// Rank orders eligible candidates: the top group first in tie-break
// order, then the rest by score descending, then tie-break order.
// Rank 1 is the engine's selection.
func Rank(eligible []Candidate, request Request) []Ranked
```

`DefaultEngine.Select` becomes Filter → Rank → first element.
`simulation.Run` calls `Filter` and `Rank` instead of sorting itself,
and keeps its consistency check against `Select` so that other
`Engine` implementations are still verified.

## Contract Changes vs v0.1

| v0.1 rule (Week 6) | v0.2 |
|---|---|
| headroom = 100 × (maxTemp − temp) / maxTemp | divided by min(20, maxTemp) |
| Equal scores broken by NodeName, then GPUUUID | With a key: hash, then NodeName, GPUUUID. Without: unchanged |
| Highest score wins | First of the top group wins; equals highest score when tolerance is 0 |
| `Decision.Score` is the best eligible score | Winner's score, ≥ best − tolerance |
| Request has 3 fields | + `TieBreakKey`, `ScoreTolerance` |

Unchanged: Filter checks and order, rejection reasons, fail-closed
rules, `Found=false` semantics, score range [0, 100], 1e-6 rounding,
statelessness, input-order independence.

## Report, Log and Fixture Changes

| Area | Change |
|---|---|
| `RankedGPU` | `TiedWithPrevious` replaced by `TopGroup` |
| Summary | "N GPUs within tolerance T of the best score; the tie-break chose it" |
| Text report note | `top group, not chosen` replaces `tied, lost tie-break` |
| Log keys | `tied` replaced by `topGroup` (count); add `scoreTolerance` and `tieBreakKeySet` (bool). The raw key is not logged |
| Fixture request | Optional `scoreTolerance`, `tieBreakKey` |
| Fixture validation | Selected score must be ≥ best expected − tolerance (instead of = best) |
| Metrics draft | Add `hymio_gpu_scheduling_top_group_size` histogram |
| New fixtures | Comfort band boundary, keyed tie spread, tolerance picks a lower score |

## Week 8 Implementation Impact

Code that must change when v0.2 is implemented:

| Area | Work |
|---|---|
| `scoring.go` | Band constant and formula |
| `types.go`, `filter.go` | Request fields and validation |
| `engine.go` + new `rank.go` | `Rank`, hash tie-break, tolerance |
| `scoring_test.go` | Exact-equality test uses the new grid (10 × score is an integer for integer inputs); monotonic test becomes "non-increasing, strictly decreasing inside the band" |
| `engine_test.go` | New expected scores; new float-rounding tie example |
| `simulation_test.go`, `example_test.go` | Recompute expected scores and output |
| `internal/simulation` | Use `Rank`; report/log fields; fixture fields; recompute fixture scores and golden reports |
| `analysis_test.go` | Finding 1 test inverts; tie-break test runs with and without key; tolerance sweep |

## Validation Plan

| Check | Target |
|---|---|
| All existing filter, conflict, permutation and order tests | Still pass, with recomputed scores |
| Tolerance 0, empty key | Same winner as v0.1 in every case where scores order the same way (checked on all fixtures) |
| Same key, shuffled input | Identical Decision and report |
| Idle clusters, distinct key per decision | Each of 4 Nodes wins 25 % ± 5 % (v0.1: 58.4 % / 5.0 %) |
| Flip rate after one scrape, same key, tolerance 0/1/2/3 | Reported for busy and idle; recommended value = smallest tolerance that at least halves v0.1 flip rate on both |
| Comfort band | 40 °C / 21 % beats 79 °C / 0 %; scores non-increasing in temperature |
| Validation | Tolerance < 0, > 10, NaN, Inf, or > 0 without key is rejected |

## Open Questions

1. Reject `ScoreTolerance > 0` without a key (proposed), or allow it?
2. Band width 20 °C: keep as a constant, or make it a Request field
   later once real GPU data exists?
3. Upper bound 10 points for the tolerance: enough?
4. Week 8 schedule: v0.2 needs about one day. Proposed: Week 8 Day 1
   implements v0.2, and the capacity model tasks move one day later,
   or the Day 5 review absorbs the slack.
