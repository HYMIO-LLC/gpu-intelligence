# Week 8 — GPU Capacity Model and Admission

## Schedule

| Day | Date | Work |
|---|---|---|
| 1 | 11/30 | Scheduling v0.2: comfort band, keyed tie-break, score tolerance, `Rank` |
| 2–4 | 12/1–12/3 | Capacity model tasks, each one day later than planned |
| 5 | 12/4 | Review; absorbs the day used by v0.2 |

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
