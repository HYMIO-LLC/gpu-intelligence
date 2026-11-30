# Week 7 — Multi-GPU Simulation Fixtures

## Goal

Define a file-based, reproducible dataset of simulated multi-node
GPU clusters for the scheduling engine.

Week 6 fixtures were Go code inside `simulation_test.go`. Week 7
moves scenarios into data files, so the Day 2 runner and later
explainability work can load them without writing Go.

Fixtures are simulated data only. They do not read kind Nodes,
Prometheus or real GPUs, and their size does not depend on the
number of Nodes in a local cluster.

## Day 1 Deliverables

| Item | Location |
|---|---|
| Fixture types, loader, validation, conversion | `operator/internal/simulation/fixture.go` |
| Format and loader tests | `operator/internal/simulation/fixture_test.go` |
| Golden, permutation and coverage tests | `operator/internal/simulation/dataset_test.go` |
| Bundled fixtures | `operator/internal/simulation/testdata/fixtures/*.json` |

`internal/simulation` depends on `internal/scheduling` and
`internal/telemetry` only. It does not import controller-runtime.

## Fixture Format

One JSON object per file. Fixture name must equal the file name
without `.json`.

```json
{
  "name": "minimal",
  "description": "Optional human-readable summary.",
  "evaluatedAt": "2026-10-29T12:00:00Z",
  "request": {
    "maxTemperatureCelsius": 80,
    "maxUtilizationPercent": 90,
    "maxTelemetryAge": "2m"
  },
  "nodes": [
    {
      "name": "node-a",
      "note": "Optional.",
      "gpus": [
        {
          "uuid": "GPU-0",
          "temperatureCelsius": {"value": 40, "age": "15s"},
          "utilizationPercent": {"value": 20, "age": "15s"},
          "memoryUsedMiB": {"value": 8192, "age": "15s"},
          "expect": {"score": 71}
        },
        {"uuid": "GPU-1", "expect": {"reason": "MissingTelemetry"}}
      ]
    }
  ],
  "expect": {
    "found": true,
    "selectedNode": "node-a",
    "selectedGPU": "GPU-0",
    "score": 71
  }
}
```

### Fields

| Field | Rule |
|---|---|
| `name` | Required, non-empty |
| `evaluatedAt` | Required, RFC 3339. Fixed evaluation time |
| `request` | Required. Must pass `scheduling.Request.Validate()` |
| `request.maxTelemetryAge` | Go duration string, e.g. `"2m"` |
| `nodes[].name` | May be empty to model a bad Node identity |
| `nodes[].gpus[].uuid` | May be empty or repeated to model bad data |
| Metric reading | Omitted or `null` = metric unavailable |
| `reading.value` | Required. JSON number, or `"NaN"`, `"+Inf"`, `"Inf"`, `"-Inf"` |
| `reading.age` / `reading.observedAt` | Exactly one is required |
| `gpus[].expect` | Required. Exactly one of `reason` or `score` |
| `expect` (top level) | Expected `Select()` result |
| `note`, `description` | Free text. JSON has no comments |

### Timestamps

`age` is measured back from `evaluatedAt`:
`ObservedAt = evaluatedAt − age`.

- `"15s"` is 15 seconds old.
- `"-30s"` is 30 seconds in the future.
- Ages make a fixture independent of wall-clock time.

`observedAt` is an absolute timestamp. Use it for clock skew and
for the zero timestamp `"0001-01-01T00:00:00Z"`, which
`telemetry.Sample.Validate()` rejects.

Each reading has its own timestamp, so one GPU can have a fresh
temperature and a stale utilization.

### Expectations

Per GPU:

- `{"reason": "<Reason>"}`: Filter must reject it with this
  reason. The reason must be one of the eight `scheduling.Reason*`
  constants.
- `{"score": N}`: the GPU must be eligible with this score,
  `N` in `[0, 100]`.

Top level:

- `found: false` requires empty `selectedNode`, `selectedGPU`
  and zero `score`.
- `found: true` requires the selected GPU to be expected eligible,
  with the same score, and that score must be the highest expected
  score.

Score comparison in tests uses a tolerance of `1e-9` to absorb
decimal rounding in hand-written values. The engine itself still
compares scores exactly.

## Loader Behavior

- `Load(path)` reads at most 4 MiB, then calls `Parse`.
  Errors name the file.
- `Parse(data)` rejects malformed JSON, unknown fields and trailing
  data. Typos such as `"nodez"` cannot silently drop a scenario.
- `Validate()` checks structure and internal consistency only.
  Telemetry values are not validated, because fixtures must be able
  to express NaN, out-of-range, missing and duplicate data.
- `Validate()` does not run the scheduler. The golden test does.
- `Candidates()` returns candidates in file order with new
  readings on every call. Ordering is Filter's job.
- `SchedulingRequest()` converts the request.

## Bundled Fixtures

All fixtures use `evaluatedAt = 2026-10-29T12:00:00Z`.

| Fixture | Nodes | GPUs | Request | Scenario | Expected winner |
|---|---|---|---|---|---|
| `hotspot-rack` | 6 | 24 | 80 °C / 90 % / 2m | Rack A lost cooling; idle GPUs there are overheated | `rack-c-node-2/GPU-c2-0`, 71.000 |
| `coldspot-bad-data` | 5 | 17 | 80 °C / 90 % / 2m | Coldest, idlest GPUs all have bad data | `warm-node-1/GPU-2`, 55.250 |
| `telemetry-gaps` | 4 | 16 | 85 °C / 80 % / 1m | Exporter outage, partial samples, scrape lag, clock skew | `gap-node-3/GPU-0`, 81.000 (age at limit) |
| `heat-wave-no-eligible` | 2 | 8 | 80 °C / 90 % / 2m | Everything hot, overloaded or unusable | `Found=false` |
| `lexical-tie` | 10 | 11 | 80 °C / 90 % / 2m | Three-way tie at 71 | `gpu-node-10/GPU-10`, 71.000 |
| `single-node` | 1 | 8 | 80 °C / 90 % / 2m | kind-sized cluster | `kind-worker/GPU-2`, 50.500 |
| `empty-cluster` | 0 | 0 | 80 °C / 90 % / 2m | No samples | `Found=false` |
| `conflicting-samples` (Day 3) | 3 | 17 | 80 °C / 90 % / 2m | Duplicate copies, timestamp conflicts, shared UUID | `dup-node-3/GPU-3a`, 71.000 |

### Hot spot: `hotspot-rack`

- Rack A: 6 of 8 GPUs exceed 80 °C, including `GPU-a1-1`
  (88 °C, 0 %). Without the temperature filter it would score 70.
- `GPU-a2-3` is 82 °C and 98 %. It reports
  `TemperatureExceeded`, because temperature is checked before
  utilization.
- `GPU-a1-3` is exactly 80 °C and stays eligible (49.000).
- Rack C node 1 is cool but busy (85–92 %); one GPU is exactly at
  90 % and stays eligible.

### Cold spot: `coldspot-bad-data`

Every one of these is idle or nearly idle (0–5 %), and all but
the `+Inf` entry are much cooler than the winner (54 °C, 35 %).
Every one must be rejected:

| Data problem | Reason |
|---|---|
| Empty Node name | `InvalidIdentity` |
| Empty GPU UUID | `InvalidIdentity` |
| 5 minutes old | `StaleTelemetry` |
| Fresh temperature, utilization 3 minutes old | `StaleTelemetry` |
| Temperature missing | `MissingTelemetry` |
| 30 seconds in the future | `FutureTelemetry` |
| Utilization `NaN` | `InvalidTelemetry` |
| Temperature `+Inf` | `InvalidTelemetry` |
| Utilization 120 % | `InvalidTelemetry` |
| Memory −1 MiB (memory is optional) | `InvalidTelemetry` |
| Zero temperature timestamp | `InvalidTelemetry` |
| Same (Node, UUID) twice, different ages | `DuplicateGPU` (both) |

### Missing data: `telemetry-gaps`

- `gap-node-1`: four GPUs with no readings at all.
- `gap-node-2`: temperature only, utilization and memory only,
  and an eligible GPU with no memory reading.
- `gap-node-3`: age exactly 1m (eligible, winner), 1m1s (stale),
  and utilization lagging 90s behind temperature.
- `gap-node-4`: 1s in the future, absolute timestamps, and values
  exactly at both limits (85 °C, 80 %).

### Tie-break: `lexical-tie`

`gpu-node-2/GPU-0`, `gpu-node-10/GPU-9` and `gpu-node-10/GPU-10`
all score 71. Names are compared as strings, so
`gpu-node-10 < gpu-node-2` and `GPU-10 < GPU-9`. This documents
that the tie-break is lexical, not numeric.

## Tests

| Test | What it proves |
|---|---|
| `TestParseValid`, `TestParseInvalid` | Every format rule above, one invalid variant per rule |
| `TestParseSelectionNotBest` | A selected GPU that is not the top expected score is rejected |
| `TestCandidates` | Age, negative age and absolute timestamps; NaN/±Inf; omitted readings are nil; file order kept; calls do not share readings |
| `TestLoad` | Valid file, invalid file names the path, 4 MiB limit, missing file |
| `TestBundledFixtures` | Each fixture's eligible set, per-GPU scores, rejection reasons and Decision match the real `Filter` and `Select` |
| `TestBundledFixturesInputOrderIndependent` | 200 seeded shuffles per fixture give an identical Decision |
| `TestBundledFixturesCoverage` | The dataset covers all eight reasons, `Found=false`, empty, single-Node and 6+ Node clusters, a top-score tie, absolute and future timestamps, NaN/Inf, eligible without memory, and eligible at the age limit |

The coverage test fails if someone removes or edits a fixture and
drops a scenario class.

## Adding a Fixture

1. Create `testdata/fixtures/<name>.json` with `"name": "<name>"`.
2. Write an expectation for every GPU and for the decision.
   Compute scores from the formula in
   `docs/design/week6/scheduling-foundation.md`.
3. Run `go test ./internal/simulation -run TestBundledFixtures -v`.

A wrong expectation fails with the GPU, the actual value and the
expected value.

## Scope Limitations

- One request per fixture. Running the same cluster under several
  requests means separate fixtures, or the Day 2 runner.
- No memory-capacity fields. `memoryUsedMiB` is carried through
  but never treated as free capacity (Week 8).
- The same UUID on two Nodes was not bundled on Day 1. Day 3
  settled the policy and added it in `conflicting-samples`.
- Fixtures do not record per-candidate explanations beyond the
  rejection reason and score. Day 2 adds runner output.

## Verification — Week 7 Day 1

```sh
cd operator
gofmt -l internal/simulation                      # no output
go test ./internal/simulation -count=1 -cover     # 98.2% statements
go test -race ./internal/simulation ./internal/scheduling -count=1
bin/golangci-lint run ./internal/simulation/...   # 0 issues
make test                                         # full suite
```

## Simulation Runner — Week 7 Day 2

Goal: run Filter and ranking on a fixture and explain the decision:
what was selected, what was rejected, why, and with which scores.

| Item | Location |
|---|---|
| Runner and expectation check | `operator/internal/simulation/runner.go` |
| Text and JSON rendering | `operator/internal/simulation/report.go` |
| Runner tests | `operator/internal/simulation/runner_test.go` |
| Golden reports | `operator/internal/simulation/testdata/reports/` |
| CLI | `operator/cmd/scheduling-sim/` |

The `scheduling` package API is unchanged.

### `Run(fixture, engine)`

1. Calls `engine.Select` for the real decision.
2. Calls `scheduling.Filter` and `scheduling.Score` to rank every
   eligible GPU: score descending, then NodeName, then GPUUUID,
   the same order as `DefaultEngine`.
3. Checks that the ranking reproduces the engine's decision:
   same `Found`, same winner and score at rank 1, and identical
   rejections. If not, `Run` returns an error instead of an
   explanation that does not match the real result.
4. Adds a detail string to every rejection, a one-line summary,
   reason counts, and the expectation check.

`Run` returns an error for an invalid request or an engine error.
A fixture that misses its expectations is not an error; it is
reported in `Expectation`.

### Report

| Field | Meaning |
|---|---|
| `candidates` | Number of input samples |
| `found`, `selected` | Engine decision; `selected` equals `ranking[0]` |
| `summary` | One sentence: winner, eligible/rejected counts, and either the margin over rank 2, the size of the tie, or "only eligible GPU". With no winner: reason counts |
| `ranking[]` | Every eligible GPU: rank, score, temperature, utilization, `tiedWithPrevious` |
| `rejected[]` | Every rejected candidate: reason from Filter plus `detail` |
| `reasons` | Count per rejection reason |
| `expectation` | `passed` and a list of mismatches against the fixture |

`ranking` and `rejected` together list every candidate exactly
once. Losing eligible GPUs appear in `ranking`, not in
`rejected`, so `Decision.Rejections` keeps its Week 6 meaning.

### Rejection Details

The reason always comes from `Filter`. The detail only describes
the values behind it.

| Reason | Example detail |
|---|---|
| `InvalidIdentity` | `empty Node name`, `empty GPU UUID` |
| `DuplicateGPU` | `2 samples reported for the same Node and GPU UUID` |
| `MissingTelemetry` | `no temperature reading`, `no temperature or utilization reading` |
| `InvalidTelemetry` | The `telemetry.Sample.Validate()` message, e.g. `invalid utilization value` |
| `FutureTelemetry` | `temperature observed 30s in the future` |
| `StaleTelemetry` | `utilization is 3m0s old, limit 2m0s` |
| `TemperatureExceeded` | `temperature 88 °C exceeds limit 80 °C` |
| `UtilizationExceeded` | `utilization 97 % exceeds limit 90 %` |

Freshness details check temperature, then utilization, which is
the same order as Filter, so the detail names the reading that
failed.

No detail mentions memory capacity. `memoryUsedMiB` only appears
when its value is invalid.

### Expectation Check

Each GPU's expected outcome and the produced outcome are compared
as multisets of `node/gpu eligible score=…` or
`node/gpu rejected <Reason>`, so duplicate copies are counted.
Scores are compared at 6 decimals, the engine's score resolution.
The decision is compared separately. Every mismatch is listed as
`expected but not produced`, `produced but not expected` or
`decision: got …, want …`.

`TestBundledFixtures` (Day 1) stays independent of the runner, so
a bug in the runner's check cannot hide a fixture error.

### CLI

```sh
cd operator
go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
go run ./cmd/scheduling-sim -format json internal/simulation/testdata/fixtures/hotspot-rack.json
```

- `-format text` (default) or `json`. JSON prints one object per
  fixture, concatenated.
- Exit code 0: all fixtures passed their expectations. 1: at
  least one mismatch. 2: usage, load or engine error.
- Reads local files only. No Kubernetes, Prometheus, reservation
  or Pod binding. Not built into the manager image.

Excerpt (`hotspot-rack`):

```
Selected rack-c-node-2/GPU-c2-0 with score 71.000; 16 of 24 candidates eligible, 8 rejected. It leads rack-c-node-2/GPU-c2-2 (67.125) by 3.875.

Eligible (16):
  RANK  NODE           GPU       SCORE   TEMP °C  UTIL %  NOTE
  1     rack-c-node-2  GPU-c2-0  71.000  40       20      selected
  2     rack-c-node-2  GPU-c2-2  67.125  41       25
  ...
  7     rack-a-node-2  GPU-a2-2  52.875  79       25
  ...

Rejected (8):
  NODE           GPU       REASON               DETAIL
  rack-a-node-1  GPU-a1-0  TemperatureExceeded  temperature 91 °C exceeds limit 80 °C
  ...
```

Observation for the Day 5 bias review: `GPU-a2-2` sits in the
rack whose cooling failed, at 79 °C, but ranks 7th of 16, above
cooler GPUs on rack B. Temperature carries 30 % of the score and
gives no penalty below the limit. Phase 1 scoring looks at each
GPU in isolation and does not consider the Node or rack.

### Golden Reports

`testdata/reports/<fixture>.txt` holds the text report for every
bundled fixture, and `telemetry-gaps.json` pins the JSON field
names. After an intended change:

```sh
go test ./internal/simulation -run TestRunGoldenReports -update
git diff internal/simulation/testdata/reports   # review before committing
```

### Tests

| Test | What it proves |
|---|---|
| `TestRunBundledFixtures` | Every fixture passes its expectations; ranking + rejected = candidates; ranks are 1..n and sorted; ties flagged exactly when scores are equal; every rejection has a detail; `selected` = rank 1 |
| `TestRunGoldenReports` | Text report for all 7 fixtures and JSON for one match the reviewed files |
| `TestWriteJSONRoundTrip` | JSON decodes back to the same report; durations are strings |
| `TestRunSummary` | The "only eligible GPU" summary |
| `TestRejectionDetail` | Detail text for every reason, including which reading a freshness detail names |
| `TestRunExpectationMismatches` | A wrong score, a wrong reason and a wrong winner are each listed, and the text report shows `FAIL (5)` |
| `TestRunRejectsInconsistentEngine` | Engine error, wrong `Found`, wrong winner, wrong score and wrong rejections all make `Run` fail |
| `TestRunInvalidRequest` | Invalid request fails in Select, and in Filter if an engine ignores it |
| `cmd/scheduling-sim` `TestRun`, `TestRunJSON` | Exit codes 0/1/2, several fixtures, help, unknown flag/format, missing file, JSON stream |

## Verification — Week 7 Day 2

```sh
cd operator
gofmt -l internal/simulation cmd/scheduling-sim   # no output
go test ./internal/simulation ./cmd/scheduling-sim -count=1 -cover
                                     # 98.4% and 87.5% statements
go test -race ./internal/simulation ./cmd/scheduling-sim ./internal/scheduling -count=1
bin/golangci-lint run ./internal/simulation/... ./cmd/scheduling-sim/... ./internal/scheduling/...
                                     # 0 issues
go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
                                     # 7 × Expectations: PASS, exit 0
make test                            # full suite
```

## Conflict Policy — Week 7 Day 3

Goal: write down how conflicting or repeated telemetry is handled,
and prove the result does not depend on input order.

Decisions (reviewed 11/26):

1. The same GPU UUID on two Nodes stays two GPUs for now. It is
   revisited in Week 9 Day 1 with the Node/GPU identity mapping.
2. Exact duplicate samples are rejected like conflicting ones.
3. No extra limit on the gap between reading timestamps.

No Filter or Request contract changed. Only the Filter doc comment
now states rules 1 and 2.

### Policy

| Conflict | Result | Why |
|---|---|---|
| Same (Node, UUID) twice, identical values and timestamps | Every copy `DuplicateGPU` | An exact repeat points to a broken pipeline. Merging would hide it |
| Same (Node, UUID), different values or ages | Every copy `DuplicateGPU` | Neither copy can be trusted. "Freshest wins" would turn a data bug into a placement |
| Three or more copies | Every copy `DuplicateGPU` | Same rule; detail shows the count |
| Duplicate that also has another defect | `DuplicateGPU` | Uniqueness is check 2, before telemetry checks |
| Duplicate with an empty Node name or UUID | `InvalidIdentity` | Identity is check 1 |
| Same UUID on two different Nodes | Two independent GPUs | **Known risk.** Physical UUIDs are globally unique, so this is most likely bad data. Deferred to Week 9 |
| Temperature and utilization observed at different times | Each reading is checked on its own against `MaxTelemetryAge` | The gap can never exceed `MaxTelemetryAge`. No new Request field |
| One reading fresh, the other stale or future | Rejected by the failing reading | Temperature is checked before utilization |
| Old or future `memoryUsedMiB` timestamp | Not checked | Memory is unused. Must be decided in Week 8 |
| Input order: candidates, Nodes, GPUs, duplicate copies | No effect on the Decision or the report | Filter sorts; ranking and tie-break are by score, then names |
| One Node split over several entries in a fixture | Allowed; entries are concatenated | Lets fixtures express any interleaving |

### Fixture: `conflicting-samples`

| Node | GPU | Case | Result |
|---|---|---|---|
| dup-node-1 | GPU-1a ×2 | Identical copies | `DuplicateGPU` ×2 |
| dup-node-1 | GPU-1b ×2 | Fresh idle copy and 5m-old copy | `DuplicateGPU` ×2 |
| dup-node-1 | GPU-1c ×3 | Triplicate, one copy missing temperature | `DuplicateGPU` ×3 |
| dup-node-1 | GPU-1d | Clean | 53.250 |
| dup-node-1 (2nd entry) | GPU-1e | Same Node, separate entry | 60.250 |
| dup-node-2 | GPU-shared | UUID also on dup-node-3 | 42.500 |
| dup-node-3 | GPU-shared | UUID also on dup-node-2 | 42.500 (loses tie-break) |
| dup-node-2 | GPU-2a | Readings 110s apart, both within 2m | 66.750 |
| dup-node-2 | GPU-2b | Temperature 1m59s, utilization 2m1s | `StaleTelemetry` (utilization) |
| dup-node-2 | GPU-2c | Temperature 1s in the future | `FutureTelemetry` |
| dup-node-3 | GPU-3a | Clean | **selected, 71.000** |
| dup-node-3 | GPU-3b | Memory reading 1h old | 61.000 |
| dup-node-3 | GPU-3c | Both readings exactly 2m old | 54.875 |

The winner is not involved in any conflict, so a Week 9 change to
the shared-UUID rule only changes the two `GPU-shared` rows.

### Tests

| Test | What it proves |
|---|---|
| `TestRunInputOrderIndependent` | For every fixture: identity, reverse and 200 seeded shuffles, each with every GPU as its own Node entry, give a deeply equal `Report` and byte-identical text report |
| `TestDuplicateConflictsAllPermutations` | All 40,320 orders of the 8 duplicate-heavy samples on dup-node-1 give the same report |
| `TestBundledFixturesCoverage` | Now also requires identical copies, conflicting copies, 3+ copies, a UUID on two Nodes, a repeated Node entry, and an eligible GPU whose readings are 1m+ apart |
| Week 6 `TestSimulationInputOrderIndependent`, `TestSelectOrderIndependent` | Unchanged and passing (engine-level permutations) |

The permutation tests compare the whole report, including rejection
details, not only the Decision.

A deliberate mutation checked that they can fail: the duplicate
detail was changed to include the first copy's timestamp in input
order, and `TestRunInputOrderIndependent` failed for
`coldspot-bad-data` and `conflicting-samples`. The mutation was
reverted.

While writing the fixture, the golden test also caught a wrong
hand-computed score (44 °C / 10 % is 76.5, not 69.5).

## Verification — Week 7 Day 3

```sh
cd operator
go test ./internal/simulation -run 'Order|Permutation|Bundled|Coverage' -count=1 -v
go test ./internal/simulation ./internal/scheduling ./cmd/scheduling-sim -count=1 -cover
go test -race ./internal/simulation ./internal/scheduling ./cmd/scheduling-sim -count=1
make test
```

## Decision Log, Metrics Draft and Failure Analysis — Week 7 Day 4

Goal: structured decision output that an operator can act on, and
no output that looks like GPU capacity.

| Item | Location |
|---|---|
| No-selection cause | `operator/internal/simulation/runner.go` |
| Decision log fields | `operator/internal/simulation/log.go` |
| CLI `-format log` | `operator/cmd/scheduling-sim/main.go` |
| Tests | `log_test.go`, `cmd/scheduling-sim/main_test.go` |
| Failure fixtures | `telemetry-outage`, `clock-behind`, `saturated-cluster` |

### No-Selection Cause

`Found=false` used to mean both "the cluster is full" and "the
telemetry is broken". These need different responses, so the
report now carries `noSelectionCause` when nothing is selected:

| Cause | Meaning | Operator action |
|---|---|---|
| `NoCandidates` | No samples at all | Check the telemetry query and Node selection |
| `TelemetryUnavailable` | Every rejection is a data problem (identity, duplicate, missing, invalid, future, stale) | Fix exporters, Prometheus or clocks. Capacity is unknown, not exhausted |
| `LimitsExceeded` | All data was trustworthy and every GPU is over a limit | The cluster is genuinely busy or hot |
| `Mixed` | Both kinds | Fix data first; the real load is partly unknown |

The text report adds a `No-selection cause:` line, so the
`empty-cluster` and `heat-wave-no-eligible` golden files gained one
line each. Nothing else in them changed.

### Decision Log

`Report.LogValues()` returns key/value pairs for exactly one log line
per decision. They work with logr
(`log.Info(simulation.DecisionLogMessage, r.LogValues()...)`) and with
`log/slog`. Message: `GPU scheduling decision`.

| Key | Type | When |
|---|---|---|
| `fixture` | string | always |
| `evaluatedAt` | RFC 3339 string | always |
| `found` | bool | always |
| `candidates`, `eligible`, `rejected` | int | always |
| `reasons` | object, reason → count | always (may be empty) |
| `selectedNode`, `selectedGPU`, `score` | string, string, float | found |
| `runnerUpNode`, `runnerUpGPU` | string | found, 2+ eligible |
| `margin` | float, winner − runner-up, rounded to 1e-6 | found, 2+ eligible |
| `tied` | bool, runner-up had the same score | found, 2+ eligible |
| `noSelectionCause` | string | not found |

Rules:

- At most 15 keys whatever the cluster size. Per-GPU rankings and
  rejection details stay in the report, not the log line.
- Values are only strings, booleans, numbers and the reasons map.
- When a controller uses this, `fixture` will be replaced by the
  policy or workload identity (Week 9/10).

CLI example (`-format log` omits `time` for reproducible output and
adds `expectationPassed`):

```json
{"level":"INFO","msg":"GPU scheduling decision","fixture":"hotspot-rack","evaluatedAt":"2026-10-29T12:00:00Z","found":true,"candidates":24,"eligible":16,"rejected":8,"reasons":{"TemperatureExceeded":6,"UtilizationExceeded":2},"selectedNode":"rack-c-node-2","selectedGPU":"GPU-c2-0","score":71,"runnerUpNode":"rack-c-node-2","runnerUpGPU":"GPU-c2-2","margin":3.875,"tied":false,"expectationPassed":true}
{"level":"INFO","msg":"GPU scheduling decision","fixture":"telemetry-outage","evaluatedAt":"2026-10-29T12:00:00Z","found":false,"candidates":10,"eligible":0,"rejected":10,"reasons":{"MissingTelemetry":6,"StaleTelemetry":4},"noSelectionCause":"TelemetryUnavailable","expectationPassed":true}
```

### Metrics Draft (not implemented)

Draft only, for Week 10. Nothing is registered and the manager
exports nothing new.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `hymio_gpu_scheduling_decisions_total` | counter | `result` (`selected`, `no_selection`), `cause` (`none` or one of 4 causes) | Decisions made |
| `hymio_gpu_scheduling_rejections_total` | counter | `reason` (8 values) | Rejected candidates |
| `hymio_gpu_scheduling_candidates` | histogram | none | Candidates per decision; buckets 0, 1, 2, 4, …, 256 |
| `hymio_gpu_scheduling_eligible_candidates` | histogram | none | Eligible per decision, same buckets |
| `hymio_gpu_scheduling_selected_score` | histogram | none | Winner score; buckets 10, 20, …, 100 |
| `hymio_gpu_scheduling_decision_margin` | histogram | none | Winner − runner-up; buckets 0, 0.5, 1, 2, 5, 10, 25 |
| `hymio_gpu_scheduling_decision_duration_seconds` | histogram | none | Engine latency (Week 10 benchmarks) |

Cardinality: at most 5 `decisions_total` series and 8
`rejections_total` series, plus fixed histogram buckets. No `node`
or `gpu` labels: they grow with the cluster and would turn decisions
into per-GPU time series. If decisions come from a policy later,
`namespace` and `policy` may be added, following the existing
`hymio_gpu_policy_*` convention.

Deliberately **not** exported:

| Metric idea | Why not |
|---|---|
| Free or available GPU memory | No capacity model until Week 8. `memoryUsedMiB` alone says nothing about free memory |
| "Available GPUs" gauge from `eligible` | Eligible is not available: there is no reservation, so two decisions can pick the same GPU |
| Per-GPU score gauge | Unbounded cardinality, and a score is a heuristic ranking, not capacity |

### No Misleading Capacity Numbers

`TestNoCapacityOutput` enforces this:

- No field or JSON tag on `Report`, `RankedGPU`, `RejectedGPU` or
  `Expectation`, and no log key, matches
  `memory|mib|capacity|free|avail|alloc|reserv`.
- No `memoryUsedMiB` value ≥ 1000 from any fixture appears in the
  text, JSON or log output.

Memory only shows up as the `InvalidTelemetry` detail
`invalid memory used value`, without the number.

A deliberate mutation that appended the memory value to rejection
details made the test fail for `hotspot-rack`, `single-node` and
`telemetry-gaps` in all three formats. The mutation was reverted.

### Failure Scenario Analysis

| Failure | Engine result | Visible signal | Coverage | Gap / owner |
|---|---|---|---|---|
| Exporter down on some Nodes | Those GPUs `MissingTelemetry`; others still compete | `reasons.MissingTelemetry` | `telemetry-gaps`, `telemetry-outage` | — |
| Exporter stuck on old values (looks idle) | `StaleTelemetry` | `reasons.StaleTelemetry` | `telemetry-outage`, `coldspot-bad-data` | — |
| Whole telemetry outage | `Found=false` | `noSelectionCause=TelemetryUnavailable` | `telemetry-outage` | — |
| Evaluator clock behind exporters | Every reading `FutureTelemetry`, `Found=false` | `TelemetryUnavailable` | `clock-behind` | No skew tolerance. Deliberately fail closed; revisit if real clusters show small skew |
| Evaluator clock ahead | Readings look old, `StaleTelemetry` | `reasons.StaleTelemetry` | `telemetry-gaps` | Same |
| Partial scrape (one metric missing) | `MissingTelemetry` | detail names the metric | `telemetry-gaps`, `telemetry-outage` | — |
| Garbage values (NaN, Inf, out of range) | `InvalidTelemetry` | detail from `Sample.Validate()` | `coldspot-bad-data` | Plausibility range, e.g. −273.15 °C accepted (Week 6 open question 3) |
| Duplicate series from the query | Every copy `DuplicateGPU` | detail shows the copy count | `conflicting-samples` | — |
| Same UUID reported by two Nodes | Two GPUs | none | `conflicting-samples` | Week 9 identity mapping |
| Cluster genuinely full or hot | `Found=false` | `noSelectionCause=LimitsExceeded` | `saturated-cluster` | — |
| Hot rack, GPUs just under the limit | Still eligible, ranked mid-table | rank and score in the report | `hotspot-rack` | Bias review (Day 5) |
| Invalid request (misconfigured limits) | Error, not `Found=false` | error from `Run` / CLI exit 2 | `TestRunInvalidRequest` | — |
| Engine and explanation disagree | Error instead of a report | error from `Run` / CLI exit 2 | `TestRunRejectsInconsistentEngine` | — |
| Two decisions pick the same GPU | Not detected | none | none | Week 8 Day 4 reservation design |
| Stale memory reading | Ignored | none | `conflicting-samples` (`GPU-3b`) | Week 8 capacity model |

### Tests

| Test | What it proves |
|---|---|
| `TestLogValues` | Fields for a clear winner, an exact tie (`margin` 0, `tied`), a rounded margin, telemetry outage and empty cluster; selection keys absent when not found |
| `TestLogValuesBounded` | ≤ 15 keys and simple value types for every fixture |
| `TestLogValuesWithSlog` | Output is one valid JSON object with no `!BADKEY` |
| `TestNoSelectionCause` | Classification table, including identity problems counted as data problems |
| `TestBundledFixturesCoverCauses` | Every cause is produced by at least one fixture; the cause is set exactly when `Found=false` |
| `TestNoCapacityOutput` | Capacity guard above |
| CLI `TestRunLog` | `-format log`: one line per fixture, no `time`, expected fields |

## Verification — Week 7 Day 4

```sh
cd operator
go test ./internal/simulation ./internal/scheduling ./cmd/scheduling-sim -count=1 -cover
                     # 98.5%, 100.0%, 89.4% statements
go test -race ./internal/simulation ./cmd/scheduling-sim -count=1
bin/golangci-lint run ./internal/simulation/... ./cmd/scheduling-sim/... ./internal/scheduling/...
                     # 0 issues
go run ./cmd/scheduling-sim -format log internal/simulation/testdata/fixtures/*.json
make test
```

## Bias and Stability Review — Week 7 Day 5

Code: `operator/internal/simulation/analysis_test.go`. Numbers below
come from `testdata/reports/bias-stability.txt`, a golden file the
test regenerates with `-update`. Random clusters use seed 20261127,
4 Nodes whose data share one distribution, 2–8 fresh GPUs per Node,
80 °C / 90 % / 2m.

No algorithm change was made. Each finding below is a decision for
review.

### Finding 1: temperature barely matters below the limit, then is a cliff

- 1 % utilization = 0.700 points; 1 °C = 0.375 points. So 1 °C is
  worth only 0.536 % utilization.
- 79 °C / 0 % scores 70.375 and beats 40 °C / 21 % (70.300): a GPU
  1 °C under the limit outranks one 39 °C cooler.
- 80 °C / 0 % scores 70.000, but 80.1 °C is rejected. Ranking jumps
  from near the top to excluded.
- The same effect is visible in `hotspot-rack`: `GPU-a2-2` (79 °C,
  in the rack that lost cooling) ranks 7th of 16.
- `TestBiasNearLimitIdleBeatsCoolBusy` pins this.

Options: a non-linear headroom term or a soft penalty in the last
few degrees below the limit; a higher temperature weight; a
Node/rack-level signal. Weights should be chosen with real workload
data, so this is proposed for Week 10/11, not changed now.

### Finding 2: on idle clusters the tie-break concentrates load

| Cluster | Top-score ties | node-a | node-b | node-c | node-d |
|---|---|---|---|---|---|
| Busy (30–80 °C, 0–90 %) | 0.3 % | 25.9 % | 27.2 % | 23.9 % | 22.9 % |
| Idle (0 %, 35–40 °C) | 88.0 % | **58.4 %** | 25.8 % | 10.9 % | **5.0 %** |

Busy clusters are fair. Idle clusters, the common case when a
cluster is empty, tie most of the time, and the lexical tie-break
then sends most decisions to the alphabetically first Node.
`TestBiasTieBreakFavorsFirstNode` pins this.

Option: keep the tie-break deterministic but key it by a stable hash
of (request identity, NodeName, GPUUUID), so different workloads
spread across tied GPUs while each decision stays reproducible. This
changes the Week 6 tie-break contract and needs the Week 10 request
identity, so it is proposed, not implemented.

### Finding 3: decisions flap between scrapes

After one scrape of noise (utilization ±2 points, temperature
±1 °C):

| Cluster | Winner GPU changes | Winner Node changes |
|---|---|---|
| Busy | 8.4 % | 6.0 % |
| Idle | 65.5 % | 47.6 % |

How far each bundled winner can drift before it loses, with all
other GPUs unchanged:

| Fixture | Margin | Utilization | Temperature |
|---|---|---|---|
| `telemetry-gaps` | 17.000 | 24.29 points | 48.17 °C |
| `coldspot-bad-data` | 5.000 | 7.14 points | 13.33 °C |
| `conflicting-samples` | 4.250 | 6.07 points | 11.33 °C |
| `hotspot-rack` | 3.875 | 5.54 points | 10.33 °C |
| `single-node` | 1.025 | 1.46 points | 2.73 °C |
| `lexical-tie` | 0 | tie | tie |

For a one-off recommendation this is harmless. Once decisions drive
placement, flapping matters together with the missing reservation
(Week 8 Day 4). Options: treat scores within a band (e.g. 1 point)
as equal and apply the Finding 2 tie-break; or hysteresis, which
needs state the engine does not have. The decision log already
records `margin` and `tied`, so flapping can be measured on real
data before choosing.

### Other review notes

- The runner rebuilds the ranking that `DefaultEngine` computes
  internally. The Day 2 consistency check makes a divergence an
  error, but the duplication remains. The Week 10 decision API
  could expose the ranking from `scheduling` and remove it.
- Week 6 open questions still open: whitespace-only identity,
  plausibility range for temperature, memory freshness (Week 8),
  shared UUID across Nodes (Week 9).

## Week 7 Delivery Summary

Goal: data-driven multi-GPU simulation and explainable decisions.

| Day | Plan | Delivered | Commit | Date |
|---|---|---|---|---|
| 1 | Fixture format and dataset | JSON fixtures, loader, 7 scenarios, golden and coverage tests | `9fd82b6` | 11/23 |
| 2 | Runner with explanations | `Run`, text/JSON reports, rejection details, expectation check, `scheduling-sim` CLI | `7eaacde` | 11/24 |
| 3 | Duplicates, timestamp conflicts, input order | Conflict policy, `conflicting-samples`, report-level permutation tests (40,320 exhaustive) | `26346b0` | 11/26 |
| 4 | Decision log, metrics draft, failure analysis | No-selection cause, bounded log line, `-format log`, metrics draft, 3 failure fixtures, capacity guard | `02230e2` | 11/26 |
| 5 | Bias and stability review, demo | Measured bias and flapping analysis, this summary | this commit | 11/26 |

Week 6 Day 5 (review and tie-break rounding fix, `de824e0`) was also
completed on 11/23.

### Delivered

- 11 fixtures, 0–10 Nodes: hot spot, cold spot with bad data,
  telemetry gaps, outage, clock skew, saturation, heat wave,
  conflicts, ties, single Node, empty.
- Every fixture's expectations checked against the real engine.
- Reports explain every candidate: rank and score, or reason plus
  detail. No-selection cause separates data failures from a full
  cluster.
- One bounded log line per decision, ready for logr or slog.
- No new Kubernetes, Prometheus, RBAC or CRD changes; the manager
  image is unchanged; no cluster was touched.

### Test Record (11/26)

| Command | Result |
|---|---|
| `gofmt -l internal cmd` | no output |
| `go test ./internal/scheduling -cover` | PASS, 100.0 %, 23 top-level / 108 incl. subtests |
| `go test ./internal/simulation -cover` | PASS, 98.5 %, 27 top-level / 132 incl. subtests |
| `go test ./cmd/scheduling-sim -cover` | PASS, 89.4 %, 3 top-level / 11 incl. subtests |
| `go test -race` (all three) | PASS |
| `golangci-lint run` (all three) | 0 issues |
| `scheduling-sim` on all 11 fixtures | 11 × `Expectations: PASS`, exit 0 |
| `make test` | PASS for every package |
| `make lint` | **FAIL, 72 issues, all in code not touched this week** (controller, telemetry, mock exporter). 0 in the packages above |

Uncovered statements are write/encode error paths and `main()`.

### Demo

```sh
cd operator
F=internal/simulation/testdata/fixtures

# Full explanations for every scenario.
go run ./cmd/scheduling-sim $F/*.json

# Hot spot: the cold aisle wins, the failed rack is rejected or ranked low.
go run ./cmd/scheduling-sim $F/hotspot-rack.json

# Same "no GPU" answer, two different causes.
go run ./cmd/scheduling-sim -format log $F/telemetry-outage.json $F/saturated-cluster.json

# Conflicts and tie-break.
go run ./cmd/scheduling-sim $F/conflicting-samples.json $F/lexical-tie.json

# Bias and stability numbers.
cat internal/simulation/testdata/reports/bias-stability.txt
```

### Decisions Needed

1. Finding 1: whether to change temperature scoring near the limit
   (proposed Week 10/11).
2. Finding 2: hash-based tie-break keyed by request identity
   (changes the Week 6 contract).
3. Finding 3: score band and/or hysteresis against flapping.
4. Carried over: shared UUID across Nodes (Week 9), memory
   freshness (Week 8), whitespace identity, temperature
   plausibility.

### Known Limitations Carried Into Week 8+

- Single-GPU requests; no capacity model; no reservation.
- Metrics are a draft only; nothing is exported.
- Simulation data only; real telemetry integration is Week 9.
- 72 pre-existing lint issues keep `make lint` red.

## Update — 11/27: Decisions on Findings 1–3

Approved 11/27, designed in
`docs/design/week7/scheduling-v0.2-design.md`, implementation in
Week 8 (no code changed this week):

1. Finding 1 → temperature comfort band (20 °C).
2. Finding 2 → tie-break by hash of an optional request key.
3. Finding 3 → configurable `ScoreTolerance`, default 0.

## Update — 11/30: v0.2 Implemented

- `testdata/reports/bias-stability.txt` now shows v0.2 numbers. The
  v0.1 numbers quoted in the Day 5 review above were produced by the
  same test before the change (commit `5dc2a60`).
- `RankedGPU.TiedWithPrevious` is replaced by `TopGroup`; log key
  `tied` is replaced by `topGroup` (count), and `scoreTolerance` and
  `tieBreakKeySet` are added. The log line is bounded at 16 keys.
- Metrics draft: add `hymio_gpu_scheduling_top_group_size`
  (histogram, buckets 1, 2, 4, 8, 16, 32). `decision_margin` can be
  negative when a tolerance is set.
- Three fixtures added: `comfort-band`, `keyed-tie`,
  `tolerance-lower-score` (14 in total).

Results against the validation plan are in
`docs/design/week7/scheduling-v0.2-design.md`.
