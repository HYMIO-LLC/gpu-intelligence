# GPU Scheduling Subsystem — Architecture

Status as of 12/25 (Week 11 Day 5). Describes what is implemented
(v0.2 with claimed memory, the Week 9 identity rule, the Node snapshot
adapter with tolerations, the read-only decision command, telemetry
smoothing and the `explain` package), and where later weeks plug in.
The `GPUPlacementRequest` controller decides requests on the leader
(Week 11 Day 4; validated in kind on Day 5).

Related documents:

| Document | Content |
|---|---|
| `docs/design/gpu-telemetry-architecture.md` | Telemetry model and Prometheus client (Week 3) |
| `docs/design/week6/scheduling-foundation.md` | v0.1 engine contract: Filter, Score, Select |
| `docs/design/week7/simulation-fixtures.md` | Fixtures, runner, conflict policy, decision log, bias review |
| `docs/design/week7/scheduling-v0.2-design.md` | v0.2 scoring and tie-break contract, validation results |
| `docs/design/week8/capacity-model.md` | Week 8 log: v0.2 implementation, capacity model |
| `docs/design/week9/node-snapshot.md` | Week 9 log: Node/GPU identity, Node snapshot, decision command, smoothing proposal |
| `docs/design/week10/decision-api.md` | Week 10 log: smoothing and query change, decision API design (approved 12/24), current placement, metrics |
| `docs/design/week11/placement-requests.md` | Week 11 plan and design: `GPUPlacementRequest`, claims, tolerations |
| `docs/architecture/*` | System diagrams (Oct). They do not yet show the scheduling subsystem |

## Purpose

Recommend one GPU, and its Node, for a single-GPU workload, from
GPU telemetry. The subsystem only recommends. It never binds or
creates Pods and never writes Nodes. Since Week 11 it writes the
status of `GPUPlacementRequest` objects (the decision and the memory
it claims) and deletes decided requests after their TTL.

## Layers

```
                 ┌────────────────────────────────────────────┐
 Week 9          │ cmd/scheduling-decision (read-only)        │
 (API: Week 10)  │ lists Nodes, builds Request, explains      │
                 └───────────────┬────────────────────────────┘
                                 │ []corev1.Node
                 ┌───────────────▼────────────────────────────┐
 Week 9          │ internal/snapshot                          │
                 │  Node rules, FetchNode per Node, TakenAt   │
                 └───────────────┬────────────────────────────┘
                                 │ []Candidate, Request, now = TakenAt
 ┌───────────────────────┐       │       ┌───────────────────────────┐
 │ cmd/scheduling-sim    │       │       │ internal/simulation (fixt.)│
 │ CLI: text/json/log    │──────►│◄──────│ Fixture → Candidates       │
 └───────────────────────┘       │       │ Run → Report, LogValues    │
                                 ▼       └───────────────────────────┘
                 ┌────────────────────────────────────────────┐
                 │ internal/scheduling                        │
                 │  Request.Validate                          │
                 │  Filter  → Eligible + Rejections           │
                 │  Score, Rank                               │
                 │  Engine.Select → Decision                  │
                 └───────────────┬────────────────────────────┘
                                 │ telemetry.Sample, Reading
                 ┌───────────────▼────────────────────────────┐
                 │ internal/telemetry                         │
                 │  Sample.Validate, Client (Prometheus)      │
                 │  Window: smoothed queries, scrape time     │
                 └────────────────────────────────────────────┘
```

Dependency rule: arrows point down only. `scheduling` imports
`telemetry` only; `explain` imports `scheduling`, `telemetry` and the
Prometheus client library; `simulation` imports `explain`,
`scheduling` and `telemetry`; `snapshot` imports `scheduling`,
`telemetry`, the `corev1` types and `logr` (for
`Toleration.ToleratesTaint`).
No `internal` package imports controller-runtime or the Kubernetes
client; only `cmd/scheduling-decision` uses client-go, for the Node
list.
This keeps the decision logic testable without a cluster.

| Package | Responsibility | Must not |
|---|---|---|
| `internal/telemetry` | GPU sample model, structural validation, Prometheus query client | Decide health or placement |
| `internal/scheduling` | Request validation, fail-closed filtering, scoring, ranking, deterministic selection | Do IO, keep state, read the clock, touch Kubernetes |
| `internal/explain` | Explain a decision: ranking and rejection rows, summary, no-selection cause, text report, decision log fields, `hymio_gpu_scheduling_*` metrics (Week 11 Day 3) | Load fixtures; import controller-runtime; decide placement |
| `internal/simulation` | Load fixtures, run the engine through `explain`, check expectations, analyses | Be imported by the manager; invent capacity numbers |
| `internal/snapshot` | Decide which listed Nodes can receive workloads (including the request's tolerations against `NoSchedule`/`NoExecute` taints), fetch their telemetry, return candidates and the time to evaluate them at | List or modify Kubernetes objects; filter or repair samples; return a partial snapshot after `ctx` ends |
| `cmd/scheduling-sim` | CLI around `simulation` | Contact Kubernetes or Prometheus; ship in the manager image |
| `cmd/scheduling-decision` | Live decision: Node list, snapshot, `explain.Explain`, log/JSON/text output | Call the API for anything but a Node list; reserve, bind or write; ship in the manager image |

## Decision Pipeline

```
Request ──► Validate ──► invalid ──────────────► error (ErrInvalidRequest)
                │
Candidates ─────┴─► Filter (7 ordered checks, 5 more for a memory request; fail closed)
                       ├─► Rejections: one reason each, sorted
                       └─► Eligible, sorted by NodeName, GPUUUID
                               │
                               ▼
                         Score each (0–100, rounded to 1e-6)
                         band = min(20 °C, maxTemp)
                               │
                               ▼
                         Rank: top group within ScoreTolerance first,
                               tie-break by hash(TieBreakKey) then names;
                               select the first
                               │
                               ▼
                         Decision{Found, SelectedNode, SelectedGPU,
                                  Score, Rejections}
```

`now` is always passed in. The engine never calls `time.Now()`.

## Invariants

These held in v0.1 and hold in v0.2:

1. Fail closed: missing, invalid, stale, future-dated, duplicated or
   badly identified telemetry is never selected. A GPU UUID reported
   by more than one Node is badly identified (Week 9).
2. Every candidate is either eligible or rejected exactly once, with
   exactly one reason.
3. Same candidates, request and `now` give the same Decision, for any
   input order.
4. `Found=false` is not an error. An invalid request is.
5. Scores are finite and within [0, 100].
6. Only the free memory reading, less the memory already claimed on
   the GPU, decides admission, and only when the request states a
   memory need. Unknown capacity and invalid claim values are never
   treated as enough. Used memory is never treated as free capacity,
   and neither memory nor claims change the score.
7. Stateless and safe for concurrent use.

## Explanation Layer

`explain.Explain` turns a Decision into a `Report`; `simulation.Run`
embeds it in a fixture report with the fixture name and expectations:

| Output | Content |
|---|---|
| Ranking | Every eligible GPU with rank, score, inputs; free memory (and claimed memory, JSON only) when memory was requested |
| Rejected | Every rejected candidate with reason and a detail string |
| Summary | One sentence: winner and margin or tie, or no-selection reason counts |
| No-selection cause | `NoCandidates`, `TelemetryUnavailable` (includes `UnknownMemoryCapacity` and `InvalidClaim`), `LimitsExceeded` (includes `InsufficientMemory`), `Mixed` |
| Expectation | Comparison with the fixture's expected outcome |
| `LogValues()` | One bounded structured log line per decision (≤ 17 keys, including `memoryRequestMiB`; `fixture` omitted for live decisions); the tie-break key and per-GPU memory are not logged |

The ranking is the engine's own (`Decision.Ranking`); `Explain`
refuses a decision that contradicts itself, so other `Engine`
implementations are still checked.

## Test Layers

| Layer | Where | Proves |
|---|---|---|
| Unit | `scheduling/*_test.go` | Every validation boundary, rejection reason (including Node/GPU identity conflicts), score formula, comfort band, ranking, hash tie-break, tolerance, 100 % statements |
| Simulation (Go) | `scheduling/simulation_test.go` | Multi-node clusters, reference model with keys and tolerances on 500 random clusters |
| Fixtures (data) | `simulation/testdata/fixtures` + `dataset_test.go` | 16 scenarios checked against the real engine; dataset coverage |
| Report goldens | `simulation/testdata/reports` | Explanation output is reviewed and stable |
| Order and conflicts | `permutation_test.go` | Report-level order independence, 40,320 exhaustive orders |
| Bias and stability | `analysis_test.go` | Fairness and flapping with and without key, tolerance sweep; numbers pinned in a golden file |
| CLI | `cmd/scheduling-sim` | Exit codes and output formats |
| Decision command | `cmd/scheduling-decision` | Exit codes, outputs, request checked before any call, only `GET /api/v1/nodes` through a real kubeconfig |
| Claims | `claims/*_test.go` | Expiry, sums per GPU, invalid claims fail closed per GPU |
| Controller (envtest) | `controller/gpuplacementrequest_*_test.go` | CRD validation; decide once, claims subtracted and released, TTL deletion, tolerations, invalid requests, telemetry outage, 20 concurrent reconciles never over-claim |
| Snapshot | `snapshot/*_test.go` | Node rules, fail-closed fetches, order independence, clock read after fetches; real Prometheus client against a test server through to `Select` |

## Roadmap Integration

| Week | Change | Touches |
|---|---|---|
| 8 | v0.2 scoring, tie-break key, tolerance, `Rank` (done, Day 1) | `scheduling`, `simulation` |
| 8 | Capacity model: free / used / reserved / requested memory (MiB), unknown capacity fails closed (designed Day 2, telemetry and mock exporter Day 3, Filter check Day 4; see `week8/capacity-model.md`) | `telemetry` model, new Filter check, fixtures |
| 8 | Reservation and double-allocation design (document only; proposed Day 5, see `week8/capacity-model.md`) | design |
| 9 | Node/GPU identity mapping: a UUID on several Nodes is rejected (done, Day 1) | `scheduling`, fixtures |
| 9 | Node snapshot adapter: read-only Node list, Candidates at a fixed `now` (done, Day 2; no RBAC change); smoothing decided Day 5 | `snapshot` |
| 9 | Read-only decision command (done, Day 3) | `cmd/scheduling-decision`, `simulation.Explain` |
| 9 | Read-only decision demo in kind, no Pod binding (done, Day 4; `docs/e2e/week9/day4`) | e2e docs, mock exporter |
| 9 | Smoothing: 1 m window for temperature and utilization, peak temperature for the limit, conservative memory, scrape-time `ObservedAt`, opt-in per client (proposed Day 5, approved 12/12, see `week9/node-snapshot.md`) | design |
| 10 | Smoothing and query change: opt-in `PrometheusClient.Window`, peak temperature limit in Filter, `-telemetry-window` (default 1m), `TelemetryUnavailable` when fetches failed (done, Day 1; see `week10/decision-api.md`) | `telemetry`, `scheduling`, `simulation`, `cmd/scheduling-decision` |
| 10 | Benchmarks (Day 2); decision API design (Day 3, approved 12/24); current placement, `PlacementSpec` with required memory and fallback tie-break key, ranking from the engine (Day 4); `hymio_gpu_scheduling_*` metrics in the decision command (Day 5); kind validation done in Week 11 Day 5 | `scheduling`, `simulation`, `cmd/scheduling-decision` |
| 11 | `GPUPlacementRequest` CRD and leader-only controller, claims in the request status (ledger rebuilt per decision), tolerations in the snapshot, engine v0.3 `ClaimedMiB`, explanation moved to `internal/explain` (planned and designed Days 1–2, approved 12/24; `explain` split, engine v0.3, tolerations and API types done Day 3; controller, `internal/claims`, manager wiring done Day 4; kind validation and `make test-e2e` done Day 5 (`docs/e2e/week11/day5`); see `week11/placement-requests.md`) | `api`, `controller`, `scheduling`, `snapshot`, `explain`, `claims` |
| 12 | Fault injection and degraded modes | tests, docs |

## Known Gaps

| Gap | Owner |
|---|---|
| Busy clusters flap after one scrape (11.6 %, v0.1 8.4 %); tolerance does not fix it | Decision command smooths over 1 m by default (Week 10 Day 1; simulated 3.1–6.2 %); with current placement and tolerance 2, 1.6–2.2 % (Week 10 Day 4). kind, three equal noisy GPUs, per decision: 38.1 % → 17.5 % with the window → 3.2 % with tolerance, key and current placement (Week 11 Day 5) |
| A smoothed snapshot costs 11 Prometheus queries per GPU Node (5 without a window), fetched one Node at a time | Not needed at demo size; revisit with Week 10 benchmarks (one query per metric for all Nodes) |
| The GPUHealthPolicy controller keeps instant queries: an exporter rollout still fails its Node fetch, and its readings carry the query time | By design (Week 9 Day 5 decision 5); revisit if the controller needs it |
| A claim keeps counting after the workload's memory shows in telemetry, until it expires or its request is deleted (double counting, the safe error) | Accepted (Week 8 Day 5); release on Pod deletion needs a Pod watch |
| The placement controller is not part of `make test-e2e` (no `PROMETHEUS_URL` in the default deployment); leader election not exercised in kind | Manual kind record (Week 11 Day 5); e2e spec in Week 12 |
| A telemetry outage and "no GPU fits" share the condition reason `NoEligibleGPU`; the cause is only in the summary, log and metric | Week 12: status cause field or distinct reason |
| The real dcgm-exporter has no `node` label; the relabel rule from Pod discovery works in kind (Day 4) | Confirm on a real GPU Node |
| Temperature plausibility range (−273.15 °C accepted) | Telemetry contract review |
| System diagrams in `docs/architecture` predate this subsystem | Update needs a LaTeX toolchain (not installed locally) |
