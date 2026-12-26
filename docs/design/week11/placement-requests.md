# Week 11 — Placement Requests and Claims

## Schedule

Status: Days 1–3 done 12/24, Day 4 done 12/25 (planned 12/21–12/24;
Week 10 Days 4–5 ran until 12/23). Day 5 done 12/25: review,
regression, kind validation and `make test-e2e` (see the Week 11
review). Days 3–5 and the Day 2 decisions **approved
12/24**; the schedule is kept and the late start is caught up within
the week. Dates follow the calendar week, as in
Week 10 (Monday to Thursday, then Saturday).

| Day | Date | Work | Commit type |
|---|---|---|---|
| 1 | 12/21 | Week 11 plan: Week 10 Day 3 decisions recorded (approved 12/24), scope, carried-over work, schedule (done 12/24) | `docs` |
| 2 | 12/22 | Design: `GPUPlacementRequest` API, controller, claims ledger, tolerations in the snapshot, explanation package, test plan (done 12/24) | `docs` |
| 3 | 12/23 | Explanation package split; engine v0.3 (`ClaimedMiB`, `InvalidClaim`); tolerations in the snapshot and the decision command; `GPUPlacementRequest` types and generated manifests (done 12/24) | `feat` |
| 4 | 12/24 | `GPUPlacementRequest` controller on the leader: decide once, claim in status, TTL cleanup, metrics on the manager; envtest (done 12/25) | `feat` |
| 5 | 12/26 | kind validation (Week 10 Day 2 scenarios plus placement requests), `make test-e2e`; Week 11 review and regression (done 12/25) | `test`, `docs` |

## Day 1 — Plan

### Inputs

| Input | Source |
|---|---|
| Six decision API decisions, **approved 12/24** as proposed | `week10/decision-api.md`, Day 3 |
| Claims design (leader-serialized ledger, `ClaimTTL`, fail-closed rules) | `week8/capacity-model.md`, Day 5 |
| `PlacementSpec` (required memory, defaults, fallback tie-break key), current placement, `Decision.Ranking` | Week 10 Day 4 |
| `hymio_gpu_scheduling_*` metrics, nil-safe, bounded labels | Week 10 Day 5 |
| Taints not evaluated by the snapshot; tolerations belong to the request | `week9/node-snapshot.md`, Day 2 |
| Carried over: Week 10 Day 2 kind validation, `make test-e2e` | Week 10 review, findings 1 and 4 |

The approved decisions, as they apply to this week:

| # | Decision | This week |
|---|---|---|
| 1 | Decisions are served through a namespaced `GPUPlacementRequest` custom resource | Days 3–4 |
| 2 | `memoryRequestMiB` required; a request is decided once; tolerations in the request | Days 3–4 |
| 3 | `TieBreakKey` = `spec.tieBreakKey`, else `metadata.uid` | Day 4 (`PlacementSpec.Request(uid)`, done in Week 10) |
| 4 | Current placement preferred inside the top group, no new parameter | Done in Week 10; exposed in the spec on Day 3 |
| 5 | Claims in Week 11, in the request status, not a separate resource; `ClaimTTL` 10 m; `InvalidClaim` per candidate | Days 3–4 |
| 6 | CRD, controller and claims in Week 11; fault injection in Week 12 | This plan |

### Scope

In Week 11:

| Item | Day |
|---|---|
| `GPUPlacementRequest` API (`gpu.hymio.dev/v1alpha1`), immutable spec, decision and claim in status | 3 |
| Engine v0.3: claimed memory subtracted before admission; `InvalidClaim` | 3 |
| Snapshot evaluates taints against the request's tolerations: new Node state `Untolerated` | 3 |
| Explanation (Report, summary, log values, metrics) usable by the manager | 3 |
| Controller on the leader, claims ledger rebuilt per decision, TTL cleanup, metrics served by the manager | 4 |
| envtest for the controller; kind validation of the command and the controller | 4–5 |

Not in Week 11:

| Item | Why |
|---|---|
| Fault injection and degraded modes | Week 12 (decision 6) |
| HTTP front end for requests | Week 10 Day 3: can be added later as a thin layer creating the same object |
| Claim release on Pod deletion | Needs a Pod watch and an owner link; the request's deletion and `ClaimTTL` release claims this week |
| Whole-GPU claims for `memoryRequestMiB: 0` | Week 10 decision 5, question 4: `0` claims nothing |
| Binding Pods, node selectors or affinity written for the caller | The subsystem recommends only |
| One query per metric for all Nodes | Week 10 Day 2: a 100-Node smoothed snapshot takes 1.9 s |
| Real dcgm-exporter relabel, system diagrams | Need a real GPU Node and a LaTeX toolchain |

### Risks

| Risk | Effect | Mitigation |
|---|---|---|
| Docker Desktop still not running (backend stuck since 12/10, no socket) | No kind run on Day 5; Week 10 Day 2 stays open a second week | Restart Docker Desktop before Day 5; envtest covers the controller without kind |
| Week 11 starts four days late | Days 3–5 have less time than planned | Schedule kept (decision 6): the work is caught up within the week; anything unfinished is listed in the Week 11 review |
| First writes to the API by the scheduling subsystem | A bug can claim memory that is never used | Claims expire after `ClaimTTL`; every claim is visible with `kubectl get gpuplacementrequests -A` |

## Day 2 — Design

Document only. Sections marked "decision" are listed in Decisions
at the end (approved 12/24).

### Purpose Change

Until now the subsystem never wrote to Kubernetes. From Day 4 the
manager writes `GPUPlacementRequest` status (decision and claim) and
deletes finished requests after their TTL. It still never binds,
creates or changes Pods, and never writes Nodes. The architecture
document's Purpose is updated when the controller lands (Day 4).

### Packages

| Package | Change | Must not |
|---|---|---|
| `api/v1alpha1` | New `gpuplacementrequest_types.go`; generated deepcopy, CRD and RBAC | Contain logic beyond validation markers |
| `internal/scheduling` | `Candidate.ClaimedMiB`, `ReasonInvalidClaim` (v0.3) | Know where claims come from |
| `internal/snapshot` | `Build` takes tolerations; `NodeUntolerated` | List or write objects |
| `internal/explain` (new) | `Explain`, `Report`, ranking and rejection rows, summary, `LogValues`, decision text and JSON writers, `SchedulingMetrics`, moved from `simulation` | Load fixtures; import controller-runtime |
| `internal/simulation` | Fixtures, `Run`, expectations, analyses; builds on `explain` | Be imported by the manager |
| `internal/claims` (new) | `Claim`, active-claim sum per GPU at a given `now`, applying it to candidates | Read the clock; import controller-runtime |
| `internal/controller` | `gpuplacementrequest_controller.go` and its status and claim helpers | Hold claims in memory between decisions |

**Explanation package (decision 1).** The architecture rule says the
manager must not import `simulation`, but the controller needs
`Explain` (summary, no-selection cause, reason counts) and the
metrics. Moving the explanation into `internal/explain` keeps the rule
and leaves fixtures out of the manager image. `simulation.Report`
embeds `explain.Report` and adds `Fixture` and `Expectation`; the
report goldens, the 18 fixtures and the command outputs must stay
byte-identical, which is the check that the move changed nothing.

### API: `GPUPlacementRequest`

Namespaced, `gpu.hymio.dev/v1alpha1`, short name `gpr`, status
subresource. Scaffolded with `kubebuilder create api --group gpu
--version v1alpha1 --kind GPUPlacementRequest` (kubebuilder 4.16 is
installed), so `PROJECT`, samples and the admin/editor/viewer roles
follow the `GPUHealthPolicy` layout.

Spec, immutable (`+kubebuilder:validation:XValidation:rule="self ==
oldSelf"`, message `spec is immutable; create a new request`):

| Field | Go type | Validation and default | Maps to |
|---|---|---|---|
| `memoryRequestMiB` | `*int64` | **Required**, minimum 0 | `PlacementSpec.MemoryRequestMiB` |
| `maxTemperatureCelsius` | `*int32` | [1, 120], default 80 | `MaxTemperatureCelsius` |
| `maxUtilizationPercent` | `*int32` | [1, 100], default 90 | `MaxUtilizationPercent` |
| `maxTelemetryAge` | `*metav1.Duration` | Default `2m`; must exceed the controller's telemetry window (checked by the controller) | `MaxTelemetryAge` |
| `scoreTolerance` | `int32` | [0, 100], default 0 | `ScoreTolerance` (decision 4) |
| `tieBreakKey` | `string` | Optional, at most 253 characters | `TieBreakKey`; empty → `metadata.uid` |
| `currentPlacement` | `*GPUPlacement{nodeName, gpuUUID}` | Optional; both fields required when present | `CurrentPlacement` |
| `tolerations` | `[]corev1.Toleration` | Optional, at most 32; operators `Lt` and `Gt` are an invalid request | Snapshot |
| `ttlSecondsAfterDecided` | `*int32` | Minimum 0, default 3600 | Controller |

Number types (decision 4): Kubernetes API conventions avoid floats
and controller-gen needs `allowDangerousTypes` for them. The limits
are integers already; `scoreTolerance` becomes whole score points
(fixtures and the Week 7–10 analyses only use 0–3). The internal `Request`
keeps `float64`.

Status:

| Field | Meaning |
|---|---|
| `observedGeneration` | Generation decided (always 1, because the spec is immutable) |
| `conditions` | `Decided`, see below |
| `decidedAt` | `metav1.Time` of the snapshot (`TakenAt`), the `now` of the decision |
| `selectedNode`, `selectedGPU` | The winner; empty without a selection |
| `score` | Winner's score as a decimal string with three places (`"85.300"`), as in the text report |
| `currentKept` | True when `currentPlacement` was given and selected |
| `noSelectionCause` | `NoCandidates`, `TelemetryUnavailable`, `LimitsExceeded`, `Mixed`; empty with a selection |
| `summary` | The report summary sentence |
| `reasons` | `map[string]int32`, rejection counts by reason |
| `nodeStates` | `map[string]int32`, Node counts by snapshot state |
| `claim` | `{nodeName, gpuUUID, memoryMiB, expiresAt}`; only when a GPU was selected and `memoryRequestMiB > 0` |

The per-GPU ranking and rejections are not stored (they grow with the
cluster); they go to the controller's decision log line, as in Week
10 Day 3.

Condition `Decided`:

| Status | Reason | When |
|---|---|---|
| True | `Selected` | A GPU was selected |
| True | `NoEligibleGPU` | Nothing eligible, including every telemetry fetch failing (`noSelectionCause: TelemetryUnavailable`) |
| True | `InvalidRequest` | `PlacementSpec.Request` failed, `Lt`/`Gt` tolerations, or `maxTelemetryAge` not above the window. Message is the validation error |

`Decided=True` is final: the controller never decides a request again.
The caller creates a new request to retry, as decided in Week 10.

Printer columns: `Decided` (reason), `Node`, `GPU`, `Score`, `Age`.

### Tolerations in the Snapshot

`Build(ctx, nodes, tolerations)`; the decision command passes its
`-toleration` flags, the controller the request's spec. New state:

| State | Rule | Fetched |
|---|---|---|
| `Untolerated` | The Node has a taint with effect `NoSchedule` or `NoExecute` that no toleration tolerates | No |

| Rule | Behaviour |
|---|---|
| Order | Terminating, Unschedulable, NotReady, **Untolerated**. Cordoned and not-ready Nodes carry automatic taints (`node.kubernetes.io/unschedulable`, `not-ready`); checking them first keeps today's states and messages |
| Matching | `corev1.Toleration.ToleratesTaint` with comparison operators disabled: an `Lt`/`Gt` toleration tolerates nothing (fail closed); the controller rejects such requests before the snapshot |
| `PreferNoSchedule` | Ignored (soft) |
| `tolerationSeconds` | Ignored, as in the kube-scheduler TaintToleration filter |
| Message | `taint nvidia.com/gpu=present:NoSchedule is not tolerated`, the first untolerated taint in the Node's order |

Decision command (decision 3): taints are now always evaluated. A
repeated `-toleration key[=value]:Effect` flag (`key:Effect` means
`Exists`, `Effect` may be empty for all effects) builds the list. The
kind control plane's `NoSchedule` taint moves it from `NoGPUTelemetry`
to `Untolerated`, one fetch fewer; the workers are untainted, so the
Week 9 and Week 10 kind results do not change.

### Engine v0.3

As designed in Week 8 Day 5, unchanged:

| Change | Rule |
|---|---|
| `Candidate.ClaimedMiB float64` | Set by the caller; 0 keeps v0.2 behaviour on every fixture |
| Check | Only with a memory request: `ClaimedMiB` NaN, ±Inf or negative → `InvalidClaim` (before the memory check); then `FreeMiB − ClaimedMiB ≥ MemoryRequestMiB`, else `InsufficientMemory` |
| Score | Unchanged |
| Explanation | `free 24000 MiB, claimed 16000 MiB, available 8000 MiB below request 16000 MiB`; ranking rows carry `claimedMiB` (JSON only, omitted when 0) |
| Fixtures | Optional per-GPU `claimedMiB`; new fixture `claims` |
| No-selection cause | `InvalidClaim` counts as `TelemetryUnavailable` like every non-limit reason (bad input data); `noSelectionCause` needs no change |

### Claims Ledger (decision 2)

Week 8 proposed a ledger loaded once by the leader, with readiness
false until loaded. Decided: **no in-memory ledger.** Each decision
lists all `GPUPlacementRequest` objects through the manager's API
reader (uncached, a consistent read from the API server) and sums the
active claims.

| Property | How |
|---|---|
| Serialized | The controller runs on the leader only (controller-runtime default) with `MaxConcurrentReconciles: 1`, and the reconciler holds a mutex from the list to the status write |
| No stale reads | The cache can lag the reconciler's own last write; an uncached list after a successful write cannot. This is what prevents D5 (two decisions on the same memory) |
| Restart and leader change | Nothing to load: the next decision lists again. No readiness gate needed |
| Release | Deleting the request (by the caller or the TTL) removes its claim; `expiresAt ≤ now` ignores it |
| Cost | One list per decision, next to 11 telemetry queries per GPU Node |

`internal/claims`:

| Function | Rule |
|---|---|
| `Active(claims, now)` | Claims with `now < ExpiresAt`; a claim with a future `CreatedAt` is still active (clock skew, Week 8) |
| `Apply(candidates, claims, now)` | Sets `ClaimedMiB` per (Node, GPU UUID) as the sum of active claims; a claim for a GPU that is not a candidate is kept and has no effect |
| Validation | A claim with negative or zero memory, an empty Node or GPU, or a zero expiry makes the sum for that GPU NaN, so the engine rejects that GPU with `InvalidClaim` instead of failing every decision (Week 10 decision 5) |

The request being decided is excluded from the sum (it has no claim
yet; a retried status write must not count itself).

### Controller

`GPUPlacementRequestReconciler`:

| Field | Meaning |
|---|---|
| `Client`, `APIReader` | Cached client for Nodes and the request; uncached reader for the ledger list |
| `Telemetry` | Its own `PrometheusClient` with `Window` = `--placement-telemetry-window` (default 1m). `GPUHealthPolicy` keeps instant queries (Week 9 decision 5) |
| `Engine` | `scheduling.Engine` |
| `Metrics` | `*explain.SchedulingMetrics` registered in controller-runtime's `metrics.Registry`; nil-safe |
| `ClaimTTL` | `--claim-ttl`, default 10m |
| `Now` | Injectable clock; nil means `time.Now` |

Set up only when `PROMETHEUS_URL` is set (decision 5): without
telemetry every request would be decided `NoEligibleGPU` for good.
The manager logs that placement requests are disabled.

Reconcile:

1. Get the request; `IsNotFound` → nothing to do (its claim is gone
   with it).
2. Decided: when `decidedAt + ttlSecondsAfterDecided` has passed,
   delete it; otherwise `RequeueAfter` the remaining time.
3. Build the request with `PlacementSpec.Request(string(uid))` and
   check tolerations and `maxTelemetryAge`; on error write
   `Decided/InvalidRequest`.
4. Take the mutex. List Nodes, build the snapshot with the
   tolerations, list requests through `APIReader`, apply active claims
   at `TakenAt` (excluding this request), `Select` with `now =
   TakenAt`, explain.
5. Write status with the decision and, when selected with memory
   requested, the claim (`expiresAt = TakenAt + ClaimTTL`), in
   `retry.RetryOnConflict` with an optimistic-lock merge patch, as in
   `GPUHealthPolicy`.
6. Release the mutex; record metrics with the duration of steps 4–5;
   log the decision line (`LogValues` plus namespace and name).

| Failure | Behaviour |
|---|---|
| Telemetry fetches fail | A decision (`NoEligibleGPU`, `TelemetryUnavailable`), not an error |
| Snapshot error (context ended, invalid Node list) or ledger list fails | Return the error; nothing written, nothing claimed; controller-runtime backs off |
| Status write fails | Return the error: the decision is not visible and nothing is claimed. The retry makes a new decision |
| Conflict on the write | Retried by `RetryOnConflict`; the spec is immutable, so only a concurrent status writer can conflict |

RBAC (generated from markers): `gpuplacementrequests` get, list,
watch, update, patch, delete; `/status` get, update, patch; Nodes
unchanged (get, list, watch). No finalizer: the request's deletion is
the release.

### Test Plan

| Area | Test | Proves |
|---|---|---|
| explain | Existing goldens, fixtures and command tests unchanged | The move changed no output |
| scheduling | `TestFilterClaims` | Claimed 0 = v0.2 on all fixtures; available equal to request / 1 MiB below; claimed above free; NaN, ±Inf, negative → `InvalidClaim`; request 0 ignores claims |
| simulation | `claims` fixture, golden, bias row; sequence check: the Week 8 two-decision example oversubscribes without claims and rejects decision B with them | Claims prevent D1 |
| claims | `TestActive`, `TestApply` | Expiry exactly at `expiresAt`; future `CreatedAt`; sums per GPU; unknown GPU; invalid claim → NaN for that GPU only |
| snapshot | `TestBuildTolerations` | Each effect, `Exists`/`Equal`, empty key, `PreferNoSchedule` ignored, `Lt`/`Gt` fail closed, order with cordoned and not-ready Nodes, untolerated Nodes not fetched |
| command | `TestRunTolerations`, usage errors | Flag parsing; tainted Node `Untolerated` without a toleration and `Included` with one |
| API (envtest) | Validation cases | Missing `memoryRequestMiB` rejected; defaults applied; out-of-range limits; spec update rejected |
| controller (envtest, Ginkgo) | Lifecycle | Selected with claim; decided once (no second decision after status changes); TTL deletion; `InvalidRequest`; telemetry down → `TelemetryUnavailable` |
| controller (envtest) | Claims | Two requests for 16000 MiB on one 24000 MiB GPU: the second goes elsewhere or `InsufficientMemory`; expired claim ignored; deleted request releases memory |
| controller | Concurrency | 20 requests created at once against one GPU: claimed sum never exceeds free memory (race detector) |
| controller | Metrics | Isolated registry; one decision per request; nil metrics safe |
| kind (Day 5) | Week 10 Day 2 scenarios; `kubectl apply` of a request and `kubectl get gpr`; claim visible; second request avoids the claimed memory; TTL deletion with a short TTL; `/metrics` shows `hymio_gpu_scheduling_*` | End to end, recorded in `docs/e2e/week11/day5/` |

### Decisions (12/24)

Decisions 1–5 approved as proposed; decision 6 changed: the schedule
is kept.

| # | Question | Decision |
|---|---|---|
| 1 | How the manager gets the explanation without importing `simulation` | Move it into a new `internal/explain`; outputs byte-identical |
| 2 | Ledger | Rebuilt for every decision from an uncached list; no in-memory ledger and no readiness gate (replaces the Week 8 load-once ledger) |
| 3 | Taints in the decision command | Always evaluated; repeated `-toleration` flag; `Lt`/`Gt` tolerate nothing |
| 4 | API number types | Integer `scoreTolerance` (whole points) and limits; `score` in status as a decimal string |
| 5 | Controller without Prometheus | Not set up when `PROMETHEUS_URL` is empty; own telemetry client with a 1m window; flags `--placement-telemetry-window`, `--claim-ttl` |
| 6 | Schedule | **Unchanged**: Days 3–5 as planned; the late start is caught up within the week; Week 12 (fault injection) is not moved |

## Day 3 — Explanation, Claims, Tolerations and API Types

Status: **done 12/24** (planned 12/23). Implements the Day 2 design
for these four parts; the controller and `internal/claims` follow on
Day 4.

### Explanation Package (decision 1)

| Item | Change |
|---|---|
| `internal/explain` | `Explain(candidates, req, now, engine)`, `Report`, `RankedGPU`, `RejectedGPU`, causes, `Reasons` (Filter order), `Request`/`Placement`/`Duration` (report form), `RequestFrom`, `Request.Scheduling`, `WriteText` (was `simulation.WriteDecisionText`), `LogValues`, `DecisionLogMessage`, `SchedulingMetrics` |
| `simulation.Report` | Embeds `explain.Report` between `Fixture` and `Expectation`, so the JSON field order is unchanged; `LogValues` puts `fixture` first, as before |
| `simulation` | Keeps `Explain(name, …)` as a thin wrapper, `Run`, fixture `WriteText`/`WriteJSON`, expectations; `Request`, `Placement`, `Duration` are aliases of the `explain` types |
| Commands | `scheduling-decision` uses `explain` only; `scheduling-sim` still uses `simulation` |
| Check | All 18 existing report goldens, the command tests and the JSON golden passed unchanged after the move, before any v0.3 change |

### Engine v0.3

| Item | Change |
|---|---|
| `Candidate.ClaimedMiB` | Memory claimed on the GPU, set by the caller; 0 = none |
| Filter | Memory steps are now 8–12: free reading present, not future, not stale, **11 `ClaimedMiB` finite and ≥ 0 else `InvalidClaim`**, 12 `free − claimed ≥ request` else `InsufficientMemory`. Only with a memory request |
| Order | `InvalidClaim` comes after the free reading's presence and freshness, so a GPU without a usable free reading keeps `UnknownMemoryCapacity`/`StaleTelemetry` (the more useful reason); the Day 2 table said "before the memory check" |
| Explanation | Detail `free 24000 MiB, claimed 16000 MiB, available 8000 MiB below request 16000 MiB`; `claimed memory NaN MiB is not a finite, non-negative amount`; ranking rows carry `claimedMiB` (JSON only) |
| Fixture | Optional `claimedMiB` per GPU (accepts `"NaN"`, `"+Inf"`); new fixture `claims` (19 in total), golden report, one new `bias-stability` row |

### Tolerations

| Item | Change |
|---|---|
| `snapshot.Builder.Build(ctx, nodes, tolerations)` | New state `Untolerated` after Terminating, Unschedulable, NotReady; `NoSchedule`/`NoExecute` only; comparison operators disabled; message names the first untolerated taint |
| Decision command | Repeated `-toleration key[=value]:Effect`; unknown effects, a missing `:` and `=value` without a key are usage errors |

### API Types

`kubebuilder create api --kind GPUPlacementRequest --resource
--controller=false` added `PROJECT`, the sample and the admin, editor
and viewer roles; `make manifests generate` the CRD and deepcopy.
Fields as in the Day 2 table, plus `memoryRequestMiB` maximum 1048576
(`scheduling.MaxMemoryRequestMiB`). The status claim type is named
`GPUMemoryClaim`; it is a status field, not a resource (Week 10
decision 5). `role.yaml` is unchanged until the controller's RBAC
markers land on Day 4.

### Tests

| Test | Proves |
|---|---|
| `TestFilterClaims`, `TestFilterClaimsIgnoredWithoutMemoryRequest`, `TestSelectClaimsDoNotChangeScore` | Boundaries, invalid values, order against other checks, no effect without a memory request or on the score |
| `TestSelectClaimsPreventDoubleAllocation` | The Week 8 two-decision example: oversubscribed without claims, `InsufficientMemory` with them |
| `claims` fixture | Golden report, 200 shuffles, bias row |
| `explain` tests | Summary cases, claims on rows and details, request JSON round trip, text, log values, metrics, nil safety, inconsistent engines, current placement (moved from `simulation`) |
| `TestBuildTolerations` | Effects, `Equal`/`Exists`, empty key, other effect, first untolerated taint named, `tolerationSeconds`, `Gt` fails closed, cordoned and not-ready Nodes keep their states, untolerated Nodes not fetched |
| `TestTolerationsFlag`, `TestRunTolerations` | Flag parsing; a tainted winner skipped without a toleration and selected with one |
| `GPUPlacementRequest CRD Validation` (envtest, 12 specs) | Defaults; missing `memoryRequestMiB`; out-of-range fields; placement without GPU; 33 tolerations; spec immutable while status updates |

### Regression (in `operator/`, 12/24)

| Check | Result |
|---|---|
| `make test` | Pass (controller 86.5 %, explain 93.2 %, scheduling 100 %, simulation 97.7 %, snapshot 100 %, telemetry 93.5 %, mock exporter 92.3 %, scheduling-sim 89.4 %, scheduling-decision 94.7 %) |
| `go test -race -count=1` on `scheduling`, `explain`, `simulation`, `snapshot`, `cmd/...` | Pass |
| `go run ./cmd/scheduling-sim` on 19 fixtures | 19 PASS |
| `make lint` | Fails on pre-existing issues only |
| Full lint list, no per-linter cap | 92, unchanged; none in Day 3 code |

## Day 4 — Controller and Claims

Status: **done 12/25** (planned 12/24). Implements the Day 2
controller and ledger design; no decision changed.

### `internal/claims`

| Item | Rule |
|---|---|
| `Claim{NodeName, GPUUUID, MemoryMiB, ExpiresAt}` | One decided request's claim, read from its status |
| `Claim.Active(now)` | `now < ExpiresAt` |
| `Apply(candidates, claims, now)` | Copy of the candidates with `ClaimedMiB` = sum of active claims on the same Node and GPU UUID; claims for GPUs that are not candidates have no effect |
| Invalid claim | Zero or negative memory, empty Node or GPU, zero expiry: `ClaimedMiB` of that GPU becomes NaN (`InvalidClaim` in the engine), even when expired; other GPUs are unaffected |

### Controller

`internal/controller/gpuplacementrequest_controller.go` and
`gpuplacementrequest_status.go`:

| Step | Behaviour |
|---|---|
| Watch | `GPUPlacementRequest` with `GenerationChangedPredicate` (status writes do not trigger), `MaxConcurrentReconciles: 1`, leader only (controller-runtime default) |
| Decided request | `RequeueAfter` until `decidedAt + ttlSecondsAfterDecided`, then delete with a UID precondition |
| Request | `PlacementSpec.Request(uid)`; `Lt`/`Gt` tolerations and `maxTelemetryAge ≤ window` are `InvalidRequest` (status written without a snapshot, `decidedAt` = now) |
| Decision, under a mutex | Node list (cache), snapshot with the request's tolerations, request list through the API reader, `claims.Apply` at `TakenAt` excluding this request, `explain.Explain`, `explain.WithFailedFetches` |
| Stale cache | If the uncached list shows this request decided or gone, nothing is written (`errAlreadyDecided`, requeue 1 s) |
| Status write | `RetryOnConflict`, fresh read through the API reader, optimistic-lock merge patch; stops if the fresh copy is decided |
| After writing | Metrics (`decision_duration_seconds` from the Node list to the write), decision log line with `name` and `namespace`, `RequeueAfter` = remaining TTL (at least 1 s) |
| Errors | Node list, snapshot, ledger list or status write: returned, nothing claimed. Telemetry failures: `NoEligibleGPU` with `TelemetryUnavailable` and the failed Node count |

`explain.WithFailedFetches` replaces the decision command's own
`TelemetryUnavailable` rule, so both report the same cause and summary.

### Manager

| Item | Change |
|---|---|
| `setupPlacementController` | Only with `PROMETHEUS_URL`; own `PrometheusClient` with `Window`; logs that decisions are disabled otherwise |
| Flags | `--placement-telemetry-window` (default 1m, whole milliseconds), `--claim-ttl` (default 10m, positive) |
| Metrics | `explain.NewSchedulingMetrics(metrics.Registry)`: the `hymio_gpu_scheduling_*` series are served on the manager's `/metrics` |
| RBAC (`role.yaml`, generated) | `gpuplacementrequests` get, list, watch, update, patch, delete; `/status` get, update, patch; Nodes unchanged |

### Tests

| Test | Proves |
|---|---|
| `TestClaimActive`, `TestApply`, `TestApplyReplacesClaimedMiB` | Expiry boundary, sums per (Node, GPU), unknown GPU, invalid claims per GPU, input not modified |
| `TestWithFailedFetches` | Cause and summary only for a decision without candidates and with failed fetches |
| `GPUPlacementRequest Controller` (envtest, 11 specs, race detector) | Selection with claim and TTL requeue; decided once (no new write after telemetry changes); claims of earlier requests subtracted, released on deletion and at expiry; no claim for memory 0; current placement kept; untolerated Node skipped and tolerated Node selected; `InvalidRequest` for `Gt`, age not above the window and a padded placement; telemetry outage as `TelemetryUnavailable`; TTL deletion and a gone request; **20 concurrent reconciles on one 50000 MiB GPU: exactly 6 × 8000 MiB claimed**, one decision metric per request |

envtest Nodes get `node.kubernetes.io/not-ready:NoSchedule` from the
API server on creation and no Node controller removes it; the specs
set the taints explicitly, otherwise every Node is `Untolerated`. In a
real cluster the Node lifecycle controller removes it.

## Week 11 Review (Day 5)

Status: **done 12/25**. Docker Desktop was restarted (the backend
stuck since 12/10 was stopped) and the kind run closes the Week 10
Day 2 work carried over twice. Records:
`docs/e2e/week10/day2/smoothing-validation.md` (Week 10 Day 2
scenarios, where the Week 10 plan puts them) and
`docs/e2e/week11/day5/placement-request-validation.md` (placement
requests).

Delivered:

| Day | Commit | Content |
|---|---|---|
| 1–2 (12/24) | `5117190` | Plan and design; Week 10 Day 3 and Day 2 decisions approved |
| 3 (12/24) | `ddf3bca`, `e96adf9` | `explain` split, engine v0.3 claims, tolerations, `GPUPlacementRequest` types |
| 4 (12/25) | `d557f91` | `internal/claims`, controller, manager wiring, RBAC, envtest |
| 5 (12/25) | `a0712a1`, `fe0c383`, this review | Review, regression, kind validation, `make test-e2e`; pre-existing lint issues fixed so that `make lint` passes |

Regression (in `operator/`, 12/25):

| Check | Result |
|---|---|
| `make test` | Pass (controller 85.9 %, claims 100 %, explain 93.3 %, scheduling 100 %, simulation 97.7 %, snapshot 100 %, telemetry 93.5 %, mock exporter 92.3 %, scheduling-sim 89.4 %, scheduling-decision 94.6 %) |
| envtest `GPUPlacementRequest` specs with `-race` | 23 of 23 pass (12 validation, 11 controller) |
| `go test -race` on `scheduling`, `explain`, `simulation`, `snapshot`, `claims`, `cmd/...` | Pass |
| `go run ./cmd/scheduling-sim` on 19 fixtures | 19 PASS |
| kind, Week 10 Day 2 checks (scenarios and decision timing) | 7 of 7 pass |
| kind, placement requests (P1–P9) | 9 of 9 pass |
| `make test-e2e` (kind) | Pass, 2 of 2 specs (111 s) |
| `make lint` | **Pass, 0 issues** (was 92 pre-existing, see below) |

kind results (cluster `hymio-week11`, Week 9 Day 4 profiles):

| Scenario | Result |
|---|---|
| Window `1m` vs `0` | Same winner (worker, 96.500) |
| Exporter rollout | `0`: worker `TelemetryFailed` for about 10 s and the winner moves; `1m`: stays `Included`, winner unchanged |
| Exporter removed | GPU gone after 21–25 s (expected 20–40 s) |
| 90 °C spike every 8th scrape | `TemperatureExceeded` with peak detail for about 61 s, average 51 °C |
| Prometheus at 0 (command and controller) | `TelemetryUnavailable`, "failed for 3 of 4 Nodes"; command exits 1; request `NoEligibleGPU` without a claim |
| Decision wall time, 3 GPU Nodes | Median 25.0 ms (window `0`) vs 35.5 ms (`1m`); the window costs about 10 ms |
| Winner change rate, equal noisy GPUs | `0` 38.1 %, `1m` 17.5 %, `1m` + tolerance 2 + key + current placement 3.2 % (per decision, 63 changes possible) |
| Sample request and claims | Claim 8192 MiB in status; later requests see 14848 and then 2848 MiB left; `NoEligibleGPU` / `InsufficientMemory` when nothing fits; memory back on delete |
| TTL 30 s | Deleted 31 s after the decision |
| Tolerations | Tainted worker `Untolerated` without a toleration or with a wrong `Equal` value; selected with `Exists` or the right `Equal`; command `-toleration` agrees |
| `/metrics` | One `hymio_gpu_scheduling_decisions_total` increment per request (11); decision 0.02–0.25 s |
| Claim TTL 45 s, manager restart | Claim still counted by the new process; released at `expiresAt` while the request remains |

Lint cleanup. The 92 issues predate Week 11. Fixing them meets the
CLAUDE.md rule that `make lint` passes before a commit:

| Linter | Issues | Fix |
|---|---|---|
| goconst | 61, all in tests | Shared test values in `controller/gpuhealthpolicy_fixtures_test.go` and `telemetry/fixtures_test.go`; `vectorSample` / `writeVector` helpers in `prometheus_reliability_test.go`; the case names `healthy` / `overheated` became `temperature within limit` / `over limit` |
| modernize | 15, tests | `any` instead of `interface{}`, `for range 2` |
| errcheck | 7 | Ignored write errors made explicit (`_, _ =`) in tests and the mock exporter's `/healthz`; `resp.Body.Close` in `telemetry/prometheus.go` |
| staticcheck | 8 | Four `ST1005` hits on error strings that start with the proper noun "Prometheus": kept as they are, with `//nolint:staticcheck` and that reason (open question 5 in CLAUDE.md is not decided here). The deprecated `Result.Requeue` in the GPUHealthPolicy controller became `RequeueAfter: 1s` when the policy changes during an evaluation; the spec update also enqueues a reconcile through the watch. Two embedded-field selectors were dropped |
| prealloc | 1, test | Removed with the helper |

The only behaviour change is the GPUHealthPolicy retry after a policy
change: before, it was immediate with rate-limiter backoff; now it is a 1 s delay. The other changes are in tests or
error handling. `make test` passes with unchanged coverage.

Findings:

| # | Finding | Action |
|---|---|---|
| 1 | A telemetry outage and "no GPU fits" share the condition reason `NoEligibleGPU`; the cause is only in the summary, the log and the metric label | Week 12: a status `cause` field or a distinct reason, so clients can retry outages without parsing text |
| 2 | A claim counts against a GPU until it expires even after the workload's memory shows in telemetry (double counting, accepted in Week 8) | Keep; release on Pod deletion needs a Pod watch (not planned) |
| 3 | The placement controller does not run in `make test-e2e` (the default deployment has no `PROMETHEUS_URL`); leader election was not exercised in kind | Week 12: e2e spec with Prometheus, or keep the manual record; envtest covers serialisation |
| 4 | envtest Nodes carry the creation taint `node.kubernetes.io/not-ready`; tests must clear it | Recorded above; no product change |
| 5 | The `ObservedAt` age from the Week 10 Day 2 quiet-cluster check is not in the decision log, so it was not checked | Add to the log values in Week 12 if still wanted |

Carried over to Week 12: findings 1, 3 and 5; fault injection as
planned.
