# Scheduling Engine v0.2 — Scoring and Tie-Break Design

Status: **design approved 11/27, implemented 11/30 (Week 8 Day 1).**
The v0.1 contract it replaces is in
`docs/design/week6/scheduling-foundation.md`. Decisions on the open
questions, implementation notes and validation results are at the end
of this document.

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

Decided 11/30: `Request.Validate()` rejects `ScoreTolerance > 0` with
an empty `TieBreakKey` (wrapping `ErrInvalidRequest`).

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

## Decisions (11/30)

| # | Question | Decision |
|---|---|---|
| 1 | Tolerance without a key | Rejected by `Request.Validate` (wraps `ErrInvalidRequest`) |
| 2 | Band width | Exported constant `TemperatureComfortBandCelsius = 20`, not a Request field |
| 3 | Tolerance upper bound | `MaxScoreTolerance = 10` |
| 4 | Week 8 schedule | v0.2 on Day 1; capacity tasks move one day later, the Day 5 review absorbs the slack |

## Implementation Notes

| Area | Implementation |
|---|---|
| `scoring.go` | Band constant; `roundScore` shared by `Score` and `Rank` |
| `rank.go` | `Rank`, `Ranked`, `tieBreakHash`. The top-group threshold `best − tolerance` is rounded to the 1e-6 score grid, so a GPU exactly `tolerance` behind stays in the group (97.9 − 2.1 is 95.80000000000001 in float64) |
| `engine.go` | `Select` = Filter → Rank → first entry |
| `filter.go` | `ScoreTolerance` checks in `Validate` |
| `Rank` input | Does not validate the request; a negative or non-finite tolerance is treated as 0 |
| Hash | FNV-1a 64 over `key ‖ 0x00 ‖ NodeName ‖ 0x00 ‖ GPUUUID`; pinned by `TestTieBreakHashIsStable`; an empty key hashes to 0 |
| `simulation` | Runner uses `scheduling.Rank`; text report shows key and tolerance on the Request line when set |
| Log line | 16 keys at most (the draft said 15): `scoreTolerance` and `tieBreakKeySet` are always present. `margin` is negative when the tolerance picks a GPU below the runner-up |

Tests added: `rank_test.go` (ordering, top group, tolerance boundary,
order independence, stable hash, key spread), Validate boundaries for
the new fields, a reference model that covers keys and tolerances (500
random clusters), and three fixtures.

## Validation Results (11/30)

Numbers from `testdata/reports/bias-stability.txt` (seed 20261127,
2000 clusters per scenario, same clusters for every configuration).

| Check | Target | Result |
|---|---|---|
| Existing tests | Pass with recomputed scores | Pass |
| Tolerance 0, empty key | Same winner as v0.1 | Same winner on all 11 existing fixtures |
| Same key, shuffled input | Identical Decision and report | Pass (permutation and shuffle tests) |
| Idle, key per decision | Each Node 25 % ± 5 % | 22.1 / 25.4 / 26.8 / 25.7 % (v0.1: 58.4 % for node-a) |
| Comfort band | 40 °C / 21 % beats 79 °C / 0 % | 85.3 vs 71.5 |
| Validation | Bad tolerances rejected | Pass |
| Flip rate, idle | ≤ 32.75 % (half of 65.5 %) | Met at tolerance 1 (19.8 %); 0 % at tolerance 2 |
| Flip rate, busy | ≤ 4.2 % (half of 8.4 %) | **Not met** at any tolerance 0–3 |

GPU-level flip rate after one scrape of noise, with a key per
workload:

| Tolerance | Busy | Idle |
|---|---|---|
| no key | 11.6 % | 38.0 % |
| 0 | 11.5 % | 40.6 % |
| 1 | 9.8 % | 19.8 % |
| 2 | 9.6 % | 0.0 % |
| 3 | 9.1 % | 0.0 % |

Mean score given up at tolerance 3: 0.401 points (busy), 0 (idle).

### Open finding: busy clusters flap more than in v0.1

Inside the band 1 °C is worth 1.5 points instead of 0.375, so the
±1 °C scrape noise moves scores about as much as ±2 % utilization.
Busy clusters flip 11.6 % instead of 8.4 %. A tolerance helps little
there: noise moves GPUs in and out of the top group, and a GPU that
enters with an earlier hash takes over. Pinned by
`TestBiasBandRaisesBusyFlips`.

The stateless engine cannot remove this alone. Candidates for review:

1. Smooth the inputs: query averaged readings (for example
   `avg_over_time` over 1–2 minutes) in the Week 9 snapshot adapter.
2. Let the caller name the current placement in the Week 10 decision
   API and prefer it while it stays in the top group.

Until then the default tolerance stays 0 and no operating value is
recommended.
