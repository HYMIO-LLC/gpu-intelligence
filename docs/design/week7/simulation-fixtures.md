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
- The same UUID on two Nodes is not bundled, because it is still
  an open review question from Week 6 Day 4.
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
