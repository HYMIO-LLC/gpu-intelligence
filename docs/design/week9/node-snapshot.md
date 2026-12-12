# Week 9 — Node/GPU Identity and Node Snapshot

## Schedule

| Day | Date | Work |
|---|---|---|
| 1 | 12/7 | Node/GPU identity mapping: a GPU UUID belongs to one Node; padded identity rejected |
| 2 | 12/8 | Node snapshot adapter: read-only Node list and telemetry to Candidates at a fixed `now` |
| 3 | 12/9 | Read-only decision command: Node list, Prometheus, snapshot, engine, one log line |
| 4 | 12/10 | kind demo with the mock exporter, including the free and reserved memory series |
| 5 | 12/12 | Smoothing decision, review and regression |

## Day 1 — Node/GPU Identity Mapping

Goal: decide how a telemetry sample is tied to a Kubernetes Node and a
physical GPU, and what happens when the two disagree. This closes the
shared-UUID question left open in Week 7 Day 3.

### Identity Sources

| Identity | Source | Notes |
|---|---|---|
| Node | Kubernetes `Node.metadata.name` | The authority. Telemetry is matched to it, never the other way round |
| Node, in telemetry | Prometheus label `node` on every DCGM series | `FetchNode` keeps only series whose `node` equals the requested Node name. The mock exporter sets it from `spec.nodeName` (downward API) |
| GPU | DCGM label `UUID` | Assigned by the driver, globally unique per physical GPU (`GPU-xxxxxxxx-…`) |
| Candidate key | (Node name, GPU UUID) | Unchanged |

New constraint: **within one snapshot, a GPU UUID maps to exactly one
Node.** The candidate key stays (Node, UUID), so duplicates on one
Node keep their Week 7 rule.

The real dcgm-exporter does not add a `node` label by itself. A
relabel rule (from the exporter Pod's Node) is needed before the
adapter can be used outside the mock setup. This is checked in the
Day 4 kind demo and needs confirming on a real GPU Node.

### Shared UUID Policy

| Case | v0.2 (Week 7) | Week 9 |
|---|---|---|
| Same UUID on two or more Nodes | Two independent GPUs | Every copy rejected: `ConflictingGPUNode` |
| Same UUID twice on one Node and once on another | `DuplicateGPU` on the first Node, second Node eligible | `DuplicateGPU` on the first Node, `ConflictingGPUNode` on the second |
| Copy with an invalid identity | `InvalidIdentity` | Unchanged, and it does not count towards a conflict |
| UUIDs differing only in case | Two GPUs | Two GPUs (exact comparison, as DCGM reports them) |
| Same UUID on different Nodes in two different snapshots | Not visible | Not a conflict; each snapshot is judged on its own |

Why reject every copy instead of keeping one:

- A physical GPU sits in one Node. Two Nodes reporting it means at
  least one series is wrong, and telemetry cannot say which: a
  rescheduled exporter Pod still scraped under its old Node, a static
  `node` label (the mock exporter falls back to
  `hymio-dev-control-plane` when `MOCK_NODE_NAME` is unset), or a
  relabel mistake.
- "Freshest wins" or "first Node wins" would turn a data bug into a
  placement, the same argument as for `DuplicateGPU`.
- Rejecting both can only lose a GPU, never place a workload on the
  wrong Node.

Why a new reason instead of `DuplicateGPU`: the operator response
differs. `DuplicateGPU` points at a query or scrape returning the same
series twice; `ConflictingGPUNode` points at Node labelling. The
explanation layer names the other Nodes.

A Node label that is wrong on only one Node (GPU from node-a reported
only as node-b) is not detectable from telemetry alone. The snapshot
only asks for Nodes in the Kubernetes Node list, so series labelled
with a non-existent Node are ignored (Day 2).

### Padded Identity

The "whitespace-only identity accepted" gap is closed in the same
check:

| Identity | Before | Now |
|---|---|---|
| `""` | `InvalidIdentity` | `InvalidIdentity` |
| `" "`, `"\t"` | Accepted | `InvalidIdentity` |
| `"node-a "`, `"\nGPU-1"` | Accepted as a distinct name | `InvalidIdentity` |
| `"node a"` (inner space) | Accepted | Accepted; Kubernetes rejects it, Filter does not validate DNS names |

Padded names are rejected, not trimmed: trimming could silently map a
sample onto another object.

### Filter Contract

Checks are renumbered; reasons for existing cases are unchanged.

| Step | Check | Reason |
|---|---|---|
| 1 | Node name and UUID non-empty, no leading or trailing whitespace | `InvalidIdentity` |
| 2 | (Node, UUID) reported once | `DuplicateGPU` |
| 3 | UUID reported by one Node only | `ConflictingGPUNode` (new) |
| 4–7 | Required readings, validity, freshness, limits | Unchanged |
| 8–11 | Memory checks when `MemoryRequestMiB > 0` | Unchanged |

Steps 2 and 3 count only candidates that pass step 1. The explanation
layer classifies `ConflictingGPUNode` as a data problem
(`TelemetryUnavailable` when it is the only kind of rejection).

### Test Data Changes

Eight fixtures and both random-cluster generators reused labels such
as `GPU-0` on every Node. They were written when the key was
(Node, UUID) only and would now be rejected. UUIDs were made unique
per Node (`GPU-<node>-<index>`, for example `GPU-gap3-0`); values and
expectations are unchanged.

| Effect | Result |
|---|---|
| Scores | Unchanged in every fixture |
| Winners without a tie-break key | Unchanged (the order is NodeName first) |
| `keyed-tie` | The keyed hash covers the UUID: winner moves from tie-node-3 to tie-node-2, still not the lexically first Node |
| `tolerance-lower-score` | Winner unchanged (tol-node-c, 84.6) |
| `conflicting-samples` | The two `GPU-shared` rows are now `ConflictingGPUNode`; 6 of 17 eligible (was 8), winner unchanged |
| Bias report, no key | Identical |
| Bias report, keyed | Re-drawn hashes, same conclusions (table below) |

| Bias figure | Week 8 | Week 9 |
|---|---|---|
| Idle, keyed, win share per Node | 22.1–26.8 % | 23.4–29.2 % |
| Idle, keyed, flips at tolerance 2 | 0.0 % | 0.0 % |
| Busy, keyed, flips at tolerance 0 / 2 | 11.5 % / 9.6 % | 11.8 % / 10.2 % |
| Busy, no key, flips | 11.6 % | 11.6 % |

The busy-cluster flapping finding still holds and stays open.

### Tests

| Test | Proves |
|---|---|
| `TestFilterGPUOnSeveralNodes` | Two and three Nodes, duplicate plus conflict, conflict before telemetry checks, case-sensitive UUIDs, invalid copies ignored, same Node not a conflict; each case also reversed |
| `TestFilterSingleCandidate` | Whitespace-only, trailing and leading whitespace rejected; inner space accepted |
| `TestSimulationDuplicateGPUIdentity` | Shared UUID rejected on both Nodes; the best GPU also reported elsewhere loses both copies and the tie partner wins |
| `TestSimulationAgainstReferenceModel` | Generator adds cross-Node copies (about 1 in 20); 500 clusters agree with the reference model and at least one conflict occurs |
| `TestRejectionDetail` | Empty and padded identity details |
| Golden reports | `conflicting-samples` shows `GPU UUID also reported by dup-node-3` |

### Verification (in `operator/`)

```sh
go test -race -cover ./internal/... ./cmd/...
go run ./cmd/scheduling-sim internal/simulation/testdata/fixtures/*.json
bin/golangci-lint run ./internal/scheduling/... ./internal/simulation/... ./cmd/scheduling-sim/...
```

| Check | Result |
|---|---|
| `internal/scheduling` | Pass, 100 % statements |
| `internal/simulation` | Pass, 98.8 % statements |
| `cmd/scheduling-sim` | Pass, 89.4 % statements |
| Race detector | Clean |
| Fixtures | 16 PASS |
| Lint on changed packages | 0 issues |

## Day 2 — Node Snapshot Adapter

Goal: turn a Kubernetes Node list and GPU telemetry into
`[]scheduling.Candidate` observed at one instant, without writing to
the cluster. This is the input side of the Day 3 read-only decision
command.

### Package

New package `internal/snapshot`:

| Item | Content |
|---|---|
| `Builder{Telemetry, Now}` | `Telemetry` is the existing `telemetry.Client`; `Now` nil means the wall clock |
| `Build(ctx, []corev1.Node) (Snapshot, error)` | One call, one snapshot |
| `Snapshot` | `TakenAt`, `Candidates` (sorted by Node, UUID), `Nodes` (one `NodeStatus` per input Node, sorted by name) |
| `NodeStatus` | Name, `NodeState`, number of GPUs taken, message |
| `StateCounts()` | Nodes per state, for the Day 3 log line |

Dependency rule: `snapshot` imports `scheduling`, `telemetry` and
`k8s.io/api/core/v1` types. It does not import controller-runtime and
does not list Nodes itself: the caller lists them with the manager's
existing read-only permissions (get, list, watch on Nodes). No RBAC
change.

### Node Rules

| Node | State | Telemetry fetched |
|---|---|---|
| Ready, not cordoned, not deleting, at least one sample | `Included` | Yes |
| Being deleted (`deletionTimestamp` set) | `Terminating` | No |
| Cordoned (`spec.unschedulable`) | `Unschedulable` | No |
| Ready condition `False`, `Unknown` or missing | `NotReady` | No |
| Fetch failed (timeout, HTTP error, invalid sample) | `TelemetryFailed` | Yes, all samples dropped |
| Fetch returned a sample labelled with another Node | `TelemetryFailed` | Yes, all samples dropped |
| Fetch succeeded with no samples (CPU Node, no exporter) | `NoGPUTelemetry` | Yes |

The first matching rule wins in the order Terminating, Unschedulable,
NotReady. Taints are not evaluated: GPU Nodes are commonly tainted
(`nvidia.com/gpu:NoSchedule`) and whether that blocks a workload
depends on its tolerations, which belong to the Week 10 request.

A missing Ready condition counts as not ready. A Node that cannot
receive workloads contributes no candidates even when its GPUs look
idle, which keeps cordoned Nodes from winning.

### Fail-Closed Rules

| Situation | Behaviour |
|---|---|
| One Node's fetch fails | That Node's GPUs are absent; others are kept. No error |
| Every fetch fails | Empty candidate list; the engine returns `Found=false`, not an error |
| Series labelled with a Node outside the list | Never fetched, so never a candidate |
| Same UUID under two listed Nodes | Both samples kept; Filter rejects both (`ConflictingGPUNode`, Day 1) |
| Stale, invalid or future samples | Kept; Filter rejects them with a reason, so the decision explains them |
| `ctx` ends during the fetches | Error, no snapshot; a partial snapshot is never returned |
| No client, empty or padded Node name, Node listed twice | Error before any fetch |

The adapter filters Nodes, not samples. Sample checks stay in one
place (`scheduling.Filter`), so a decision built from a snapshot
explains every rejected GPU the same way as a fixture does.

### Time

`TakenAt` is read once, after the last fetch returns, and is meant to
be passed as `now` to `Select`. This follows the GPUHealthPolicy
controller: Prometheus instant-query timestamps can be later than the
start of the fetches, and reading the clock first would turn fresh
samples into `FutureTelemetry`.

Readings inside one snapshot can be up to one fetch duration apart.
Each reading is still checked on its own against `MaxTelemetryAge`.

### Fetch Cost

Nodes are fetched one at a time in name order. Each `FetchNode`
issues 5 instant queries and is bounded by the client's 5 s budget,
so a snapshot of N GPU Nodes costs 5N queries and, when Prometheus is
down, up to 5N seconds unless the caller's `ctx` is shorter. Every
query returns the series of all Nodes and the client keeps one Node's
series, so the query count, not the data, grows with N.

Accepted for the read-only demo. A single fetch for all Nodes (one
query per metric) is the planned fix if Day 3 or Day 4 shows the cost
matters; it would change `telemetry.Client`, so it is not done here.

### Smoothing

Not added. The busy-cluster flapping finding (11.6 % after one scrape)
comes from score noise between scrapes; smoothing (for example
`avg_over_time` over 1–2 minutes) would change the PromQL in the
telemetry client, not the snapshot. The decision is part of Day 5.

### Tests

| Test | Proves |
|---|---|
| `TestBuildNodeStates` | Every Node rule above, including missing and Unknown Ready, cordoned before not ready, taints ignored, foreign sample, and which Nodes are fetched |
| `TestBuildMixedClusterSortedAndOrderIndependent` | Five Nodes in two input orders: same candidates, Node order, states and counts; fetches in name order; input not modified |
| `TestBuildInvalidInput` | Missing client, empty, padded and repeated Node names fail before any fetch |
| `TestBuildContextCanceled` | Canceled context returns an error, not a partial snapshot |
| `TestBuildReadsClockAfterFetches` | `TakenAt` is read after the last fetch |
| `TestBuildWithPrometheusClientAndEngine` | Real `PrometheusClient` against a test server: a control-plane Node without GPUs, a cordoned Node with an idle GPU, a series for a Node outside the list, a UUID on two Nodes, then `Select` with a memory request: expected winner and rejections |
| `TestBuildPrometheusUnavailable` | HTTP 503 gives `TelemetryFailed` and `Found=false` without an error |

### Verification (in `operator/`)

```sh
go test -race -cover ./internal/snapshot/...
bin/golangci-lint run ./internal/snapshot/...
make test
```

| Check | Result |
|---|---|
| `internal/snapshot` | Pass, 100 % statements |
| Race detector | Clean |
| Lint on the new package | 0 issues |
| `make test` | Pass |
| Full lint list, no per-linter cap | 92, same as the end of Week 8; none in Week 9 code (`make lint` still fails on the pre-existing issues) |

## Day 3 — Read-Only Decision Command

Goal: run the whole pipeline against a live cluster in one command,
without writing to it: list Nodes, build a snapshot from Prometheus,
run the engine at `TakenAt` and print one decision log line. This is
the tool for the Day 4 kind demo.

### Command

New command `cmd/scheduling-decision`:

```sh
go run ./cmd/scheduling-decision -prometheus-url http://localhost:9090
go run ./cmd/scheduling-decision -format text -memory-request-mib 8192
go run ./cmd/scheduling-decision -context kind-hymio-dev -format json
```

| Flag | Default | Meaning |
|---|---|---|
| `-prometheus-url` | `$PROMETHEUS_URL` | Required, same variable as the manager |
| `-kubeconfig`, `-context` | kubectl rules | `KUBECONFIG`, `~/.kube/config` or in-cluster |
| `-max-temperature-celsius` | 80 | `Request.MaxTemperatureCelsius` |
| `-max-utilization-percent` | 90 | `Request.MaxUtilizationPercent` |
| `-max-telemetry-age` | 2m | `Request.MaxTelemetryAge` |
| `-memory-request-mib` | 0 | `Request.MemoryRequestMiB`; 0 skips the memory check |
| `-tie-break-key`, `-score-tolerance` | empty, 0 | As in v0.2; a tolerance needs a key |
| `-timeout` | 1m | One budget for the Node list and every fetch |
| `-format` | `log` | `log`, `json` or `text` |

Defaults match the fixtures (80 °C, 90 %, 2 m).

| Exit code | Meaning |
|---|---|
| 0 | A GPU was selected |
| 1 | No GPU is eligible (`Found=false`); the output still explains why |
| 2 | Usage error, invalid request, kubeconfig or Node list failure, snapshot error |

`Found=false` is not an error of the engine, but it gets its own exit
code so that a script can tell it apart from a selection.

### Pipeline

```
flags ──► Request.Validate ──► invalid: exit 2, no API call
             │
             ▼
   Node list (GET /api/v1/nodes, pages of 500)
             │
             ▼
   snapshot.Build (Prometheus client, 5 s per Node)
             │  Candidates, Nodes, TakenAt
             ▼
   simulation.Explain(candidates, request, TakenAt, engine)
             │
             ▼
   log line | JSON | text
```

The request is validated before the kubeconfig is read, so a bad flag
never reaches the cluster or Prometheus.

### Read-Only Guarantee

| Item | How |
|---|---|
| Kubernetes | The only call is a Node list. `TestKubernetesListerIsReadOnly` runs the command through a real kubeconfig against a fake API server and asserts the request log is exactly `GET /api/v1/nodes` |
| Permissions | get/list on Nodes, already granted to the manager; for a person, the kubeconfig user's own rights. No RBAC change |
| Prometheus | Instant queries only, through the existing client |
| Image | Not built into the manager image (the Dockerfile builds `cmd/main.go` only) |

### Explanation Reuse

`simulation.Run` was split so that live decisions are explained by the
same code as fixtures:

| Function | Change |
|---|---|
| `simulation.Explain(name, candidates, request, now, engine)` | New. Select, Filter, Rank, consistency check, summary; no expectations |
| `simulation.Run(fixture, engine)` | Now `Explain` plus the expectation check; output unchanged |
| `simulation.RequestFrom(scheduling.Request)` | New. Report form of a request |
| `simulation.WriteDecisionText` | New. Text report without the fixture name and the expectations block |
| `Report.LogValues()` | The `fixture` key is omitted when the report has no name |
| Empty-cluster summary | "the fixture has no candidates" → "there are no candidates" (golden updated) |

`snapshot.NodeStatus` gained JSON tags (`name`, `state`, `gpus`,
`message`) for the JSON output.

### Log Line

One JSON line through `log/slog`, message `GPU scheduling decision`:
the simulation decision fields (without `fixture`) plus two snapshot
keys.

| Key | Content |
|---|---|
| `evaluatedAt` | `TakenAt` |
| `nodes` | Number of listed Nodes |
| `nodeStates` | Nodes per snapshot state, for example `{"Included":2,"NoGPUTelemetry":1,"Unschedulable":1}` |
| Others | As the Week 7 decision log: counts, reasons, selection, runner-up, margin, request flags |

The key set stays bounded: at most six states, never one key per Node
or GPU. Per-Node messages (fetch errors, cordoned) are in the JSON and
text outputs only.

### Tests

| Test | Proves |
|---|---|
| `TestRunLogLine` | One JSON line; cordoned best GPU skipped, memory-short GPU rejected, control plane `NoGPUTelemetry`; `nodeStates` counts; no `fixture` key |
| `TestRunNoEligibleGPU` | Prometheus 503 (`TelemetryFailed`, `NoCandidates`) and every GPU over the limits (`LimitsExceeded`) exit 1 with an explanation |
| `TestRunJSON`, `TestRunText` | Node order, selection, request; no expectations or fixture name; no trailing spaces |
| `TestRunUsageErrors` | Help, unknown flag, missing URL, format, extra argument, zero timeout, invalid request: exit 2 and the Node list is never called |
| `TestRunPrometheusURLFromEnv` | `PROMETHEUS_URL` is used when the flag is absent |
| `TestRunFailures` | Client setup, Node list, duplicate Node names, canceled context: exit 2 and no partial decision |
| `TestListNodesPages` | Continue tokens followed with limit 500; only `list nodes` calls |
| `TestKubernetesListerIsReadOnly`, `TestKubernetesListerErrors` | Real kubeconfig path; missing file and unknown context fail |
| `TestExplainMatchesRun` | For all 16 fixtures, `Explain` equals the `Run` report without expectations |
| `TestRequestFromRoundTrip`, `TestLogValuesWithoutName`, `TestWriteDecisionText` | Conversions and output variants |

### Verification (in `operator/`)

```sh
go test -race -cover ./cmd/scheduling-decision/... ./internal/simulation/... ./internal/snapshot/...
bin/golangci-lint run ./cmd/scheduling-decision/... ./internal/simulation/... ./internal/snapshot/...
make test
```

| Check | Result |
|---|---|
| `cmd/scheduling-decision` | Pass, 94.0 % statements (the uncovered lines are `main` and write errors) |
| `internal/simulation` | Pass, 98.8 % statements |
| `internal/snapshot` | Pass, 100 % statements |
| Race detector | Clean |
| Lint on changed packages | 0 issues |
| `make test` | Pass |
| Full lint list, no per-linter cap | 92, unchanged; none in Week 9 code |

## Day 4 — kind Demo

Goal: run the Day 3 command against a real API server and Prometheus
with several GPU Nodes, and check the open identity question: can the
`node` label come from a relabel rule instead of the exporter?

Full record: `docs/e2e/week9/day4/scheduling-decision-validation.md`.

### Setup

| Item | Value |
|---|---|
| Cluster | kind `hymio-week9`: control plane without GPUs, three workers |
| Exporters | One DaemonSet per profile (idle, busy, small free memory), selected by a Node label; UUID `GPU-MOCK-<Node>` |
| Node label | Exporters serve `UUID` only; Prometheus sets `node` from `__meta_kubernetes_pod_node_name` |

The mock exporter now reads its values from `MOCK_TEMPERATURE_CELSIUS`,
`MOCK_UTILIZATION_PERCENT`, `MOCK_MEMORY_USED_MIB`,
`MOCK_MEMORY_FREE_MIB`, `MOCK_MEMORY_RESERVED_MIB`, and drops the
`node` label with `MOCK_OMIT_NODE_LABEL=true`. Defaults are unchanged;
an unparsable value is a start-up error.

### Results

| Scenario | Result |
|---|---|
| Baseline, 8192 MiB | idle worker selected (96.5); small worker `InsufficientMemory`; control plane `NoGPUTelemetry` |
| Cordoned best Node | `Unschedulable`, not fetched; busy worker selected |
| Temperature limits 40 / 30 °C | `TemperatureExceeded`; at 30 °C no selection, `LimitsExceeded`, exit 1 |
| Same UUID on two Nodes | Both copies `ConflictingGPUNode` |
| Free memory series removed | `UnknownMemoryCapacity` with a memory request; eligible without one |
| Exporter removed | `NoGPUTelemetry` once the Pod is gone |
| Prometheus unreachable | Every Node `TelemetryFailed`, no selection, exit 1, no error |
| ServiceAccount with `list nodes` only | Same decision as the baseline |
| Relabelled `node` label | Correct Node on every series, no `exported_node` |
| Fetch cost | 3 GPU Nodes, 15 queries, 0.03 s for the whole command |

### Findings for Day 5

| Finding | Effect | Day 5 option |
|---|---|---|
| Exporter rollout: old and new Pod series overlap for about 20 s; `FetchNode` reports `duplicate GPU UUID` | Node `TelemetryFailed`, decision moves to another Node, then back | Aggregate by `(node, UUID)` in the query, or keep the newest scrape |
| Instant queries stamp every reading with the query time | `MaxTelemetryAge` cannot reject a live reading; Prometheus staleness (or the 5-minute lookback) decides instead | Query the scrape time (`timestamp()`) or an `*_over_time` window together with smoothing |
| All fetches failed is explained as `NoCandidates` | Same summary as an empty cluster; the log line's `nodeStates` tells them apart | Pass snapshot states to the explanation, or keep and document |

### Tests

| Test | Proves |
|---|---|
| `TestLoadConfig` | Defaults, every value overridden, memory and node switches, invalid values name their variable |
| `TestMetricsEndpointWithoutNodeLabel` | Series served with `UUID` only |
| `TestParseBoolEnv` | Switch parsing (renamed from `TestParseOmitMemoryCapacity`) |

### Verification

```sh
cd operator
go test -race -cover ./cmd/...
bin/golangci-lint run ./cmd/...
make test
```

| Check | Result |
|---|---|
| `cmd/mock-dcgm-exporter` | Pass, 89.8 % statements (was 67.9 %) |
| kind scenarios | 10 of 11 as expected; the exporter rollout case is finding 1 |
| Lint on the exporter | Only the pre-existing unchecked `Fprintln` in `/healthz` |
| `make test` | Pass |

## Day 5 — Smoothing Decision

Status: **approved 12/12 (decisions below), not implemented.** It
changes the queries of the shared telemetry client and is implemented
in Week 10 together with the decision API.

Goal: decide how readings are smoothed, and settle the three Day 4
findings that depend on the query (exporter rollout, query-time
stamps, all fetches failed).

### Measurement

`TestSmoothingReport` (golden `simulation/testdata/reports/smoothing.txt`)
averages each GPU over the last N scrapes and counts winner changes
between two decisions one scrape apart. It reuses the Week 7 clusters
and noise (utilization ±2, temperature ±1 °C) under two models:
*drift* (each scrape moves from the previous one, as in the bias
report) and *noise* (each scrape scatters around a fixed value). Real
data lies between the two.

Busy clusters, GPU winner changes (v0.1 unsmoothed: 8.4 %):

| Request | Model | N=1 | N=2 | N=4 (1 m) | N=6 (1.5 m) |
|---|---|---|---|---|---|
| No key | drift | 12.0 % | 8.0 % | 5.8 % | 4.5 % |
| No key | noise | 12.0 % | 5.7 % | 3.0 % | 2.0 % |
| Key, tolerance 0 | drift | 12.2 % | 8.0 % | 6.2 % | 4.3 % |
| Key, tolerance 0 | noise | 12.2 % | 5.5 % | 3.1 % | 1.8 % |

N=1 differs slightly from the bias report (11.6 / 11.8 %) because the
analysis draws its own random stream.

Idle clusters change little (40 % → 33–38 % without tolerance): idle
GPUs tie, and averaging cannot break a tie the way a tolerance with a
key does. With key and tolerance 2, drift raises idle flips from 0 to
4–8 %: a longer window lets GPUs drift further apart than the 2-point
group. Tolerance stays the fix for idle clusters, and smoothing the fix
for busy ones.

Cost, the lag: an idle GPU at 40 °C that goes to 100 % utilization
stays eligible for N−1 scrapes (0 s, 15 s, 45 s, 75 s). The decision
then steers new work onto a GPU that has just become busy. This is the
same window as the missing reservation (a second decision before the
next scrape), which the Week 8 Day 5 claims design covers.

`TestSmoothingReducesBusyFlips` pins the basis: a longer window never
flips more, and N=4 brings v0.2 below the v0.1 rate under both models.
N=4 halves the unsmoothed rate only under the noise model.

### Prometheus Behaviour (kind)

Checked against the Day 4 cluster; record in
`docs/e2e/week9/day5/smoothing-queries.txt`.

| Query | Result |
|---|---|
| `DCGM_FI_DEV_GPU_TEMP` (current) | Every value is stamped with the query time |
| `timestamp(DCGM_FI_DEV_GPU_TEMP)` | The scrape time of the latest sample (2–14 s old at a 15 s scrape) |
| `avg by (node, UUID) (avg_over_time(DCGM_FI_DEV_GPU_UTIL[1m]))` | One series per GPU, `node` label kept |
| Exporter removed, instant series | Gone between 20 s and 40 s |
| Exporter removed, `avg_over_time[1m]` | Still present at 40 s, gone by 65 s |
| Exporter removed, `timestamp()` | Disappears with the instant series |

A windowed query alone would keep a removed GPU for up to one window
longer than today. The smoothed value must therefore be gated on the
latest sample.

### Proposal

| # | Decision | Why |
|---|---|---|
| 1 | Temperature and utilization: `avg by (node, UUID) (avg_over_time(M[1m]))` | N=4 at a 15 s scrape: busy flips below v0.1 under both models; lag 45 s |
| 1a | Peak temperature: `max by (node, UUID) (max_over_time(DCGM_FI_DEV_GPU_TEMP[1m]))` as a second reading. The temperature limit is checked on the peak, the score uses the average | A short spike above the limit inside the window rejects the GPU (fail closed). Without a window there is no peak reading and the limit uses the instant reading, as today |
| 2 | Free memory: `min by (node, UUID) (min_over_time(M[1m]))`; used and reserved: `max … max_over_time` | Admission must not see more free memory than any recent scrape showed (fail closed). Averaging free memory would hide a fresh allocation |
| 3 | `ObservedAt` = `max by (node, UUID) (timestamp(M))`; a value without a timestamp series is dropped | Closes the Day 4 query-time finding: `MaxTelemetryAge` checks the scrape time again, and a removed exporter disappears as fast as today |
| 4 | Grouping by `(node, UUID)` merges series of one GPU on one Node | Closes the Day 4 rollout finding: old and new exporter Pods report the same GPU and no longer fail the Node. A UUID on two Nodes stays two series, so `ConflictingGPUNode` is unaffected |
| 5 | Opt-in: `PrometheusClient.Window` (zero = today's instant queries). The decision command sets 1 m, the GPUHealthPolicy controller keeps 0 | The controller uses the same `FetchNode` for health and alerts; averaging would delay an overheat condition by up to a minute |
| 6 | Window is a command flag `-telemetry-window` (default 1m) and must be less than `MaxTelemetryAge` | One window per decision; a window longer than the age limit would mix in readings the request rejects |
| 7 | All fetches failed: when there are no candidates and at least one Node is `TelemetryFailed`, the cause is `TelemetryUnavailable`, not `NoCandidates` | Closes the third Day 4 finding; an empty cluster keeps `NoCandidates` |

Not chosen:

| Option | Why not |
|---|---|
| Smooth in the engine (state across decisions) | The engine is stateless by contract; state belongs to the Week 10 current placement option |
| Exponential weighting | PromQL's `double_exponential_smoothing` is experimental and models a trend; a plain 1 m mean is enough to reach the target |
| Larger tolerance instead | Week 8 showed tolerance does not fix busy flapping (11.8 % → 9.6 % at 3 points) |

Query cost: decision 3 adds one `timestamp()` query per metric and
decision 1a one peak query, 11 per Node instead of 5 (33 for the Day 4
demo). One query per metric for all Nodes (the Day 2 fetch-cost fix)
brings it to 11 per snapshot and fits the same change.

### Decisions (12/12)

| # | Question | Decision |
|---|---|---|
| 1 | Default window: 1 m or 30 s | **1 m** (`-telemetry-window` default `1m`) |
| 2 | Temperature limit on the average or on a peak reading | **Separate peak reading** (`max_over_time`); limit on the peak, score on the average (decision 1a) |
| 3 | Implement before the decision API or with it | **With the Week 10 decision API** |

Implementation impact of decision 1a: `telemetry.Sample` gains an
optional peak temperature reading, set only when the client has a
window. `scheduling.Filter` checks `MaxTemperatureCelsius` against the
peak when present, otherwise against the temperature reading; `Score`
is unchanged. Rejection details name the peak value. Fixtures without
a peak keep their results.

### Tests (Day 5)

| Test | Proves |
|---|---|
| `TestSmoothingReport` | Flip rates per window, model and request; lag per window; golden file |
| `TestSmoothingReducesBusyFlips` | Monotonic in the window; N=4 below the v0.1 busy rate under both models |

## Week 9 Review (Day 5)

Delivered:

| Day | Commit | Content |
|---|---|---|
| 1 (12/8) | `991419d` | Node/GPU identity: `ConflictingGPUNode`, padded identity rejected |
| 2 (12/8) | `b2a8d53` | Node snapshot adapter `internal/snapshot` |
| 3 (12/10) | `c3d0960` | Read-only decision command, `simulation.Explain` |
| 4 (12/10) | `9ba1d5b` | kind demo, configurable mock exporter, relabelled `node` label |
| 5 (12/12) | `a27e6c7`, this commit | Smoothing measurement and proposal, review, regression; decisions |

Regression (in `operator/`, 12/12):

| Check | Result |
|---|---|
| `make test` | Pass (controller 86.5 %, scheduling 100 %, simulation 98.8 %, snapshot 100 %, telemetry 91.6 %, mock exporter 89.8 %, scheduling-sim 89.4 %, scheduling-decision 94.0 %) |
| `go test -race -count=1 ./internal/... ./cmd/...` | Pass |
| `go run ./cmd/scheduling-sim` on 16 fixtures | 16 PASS |
| `make test-e2e` (kind) | Pass, 2 of 2 specs |
| `make lint` | Fails on 68 reported issues, all pre-existing |
| Full lint list, no per-linter cap | 92, unchanged since Week 8; none in Week 9 code |

Findings:

| # | Finding | Action |
|---|---|---|
| 1 | The telemetry client is shared by the controller and the decision command; a query change for scheduling would also change health evaluation | Smoothing is opt-in per client (decision 5) |
| 2 | A windowed query keeps a removed exporter's GPU visible for up to one window | Gated on `timestamp()` (decision 3), checked in kind |
| 3 | The three Day 4 findings depend on the same query change | Folded into the proposal (decisions 3, 4, 7) |
| 4 | `make lint` still fails on pre-existing issues | Unchanged; cleanup timing still open |

Carried over: smoothing and query change (approved 12/12, with the Week 10 decision API),
reservation implementation (Week 8 Day 5 design), the real
dcgm-exporter `node` relabel and the MiB unit on a real GPU Node,
fetch cost at larger Node counts (Week 10 benchmarks).
