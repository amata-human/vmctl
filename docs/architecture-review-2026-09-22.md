<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Architecture review — 22 September 2026

**Recommendation: consolidate ownership in the existing modular monolith.**
The project has useful foundations: typed application operations, explicit
resource identity, durable recovery records, narrow provider interfaces, and
failure-injection tests. The principal risk is that adding a lifecycle feature
requires reasoning across several partially overlapping owners. A distributed
service split would add failure boundaries before resolving that problem.

This is a source and design review of fetched `main` at `46facab`, not a runtime
qualification or a claim that the suspected risks are demonstrated bugs.
Implementation sketches below are proposals, not implemented APIs. No stack
YAML, compatibility contract, or runtime behavior was changed for this review.
Untracked local files were retained; conclusions below refer to the cited core
files rather than the untracked example additions.

**What exists today**

```mermaid
flowchart TD
    CLI[CLI client] --> IPC[Unix socket: argv, environment, file descriptors]
    IPC --> RUN[Daemon command runner]
    RUN --> PARSE[CLI parsing in daemon]
    PARSE --> APP[Typed application services]
    BMC[BMC vsock transport] --> BROKER[Power broker and durable workers]
    BROKER --> APP
    BROKER --> STATE[SQLite state and operation claims]
    APP --> STACK[Stack orchestration]
    STACK --> LIFE[Resource lifecycle services]
    APP --> LIFE
    LIFE --> STATE
    LIFE --> PROVIDERS[QEMU backend, network, disk and artifact providers]
    RECOVERY[Startup and background reconciliation] --> LIFE
    RECOVERY --> STATE
    PROVIDERS --> CLIENTS[Third-party clients: QMP, processes, ip, registries]
```

The daemon is already more than a command server: it also schedules recovery,
monitors runtime exits, brokers BMC operations, and serves device capabilities.
That is reasonable for a local infrastructure tool, provided each responsibility
has one internal owner. CLI transport remains command-shaped, while BMC control
already has a typed application adapter.

A filesystem census of `internal/`, excluding `testdata` and `_test.go`, found
352 Go files and 67,542 lines, plus 309 test files. These are scope indicators,
not quality scores. The larger files include `vmd/power.go` (1,146 lines),
`lifecycle/machine_service.go` (871), `lifecycle/service.go` (846),
`app/stack.go` (674), and `stack/up.go` (611). Responsibility crossings matter
more than those sizes.

**Findings, in priority order**

1. **High: power operation policy belongs to the transport package.**
   [`vmd/power.go`](../internal/vmd/power.go) contains protocol handling,
   binding resolution, operation coalescing/supersession, persistent operation
   admission, workers, timeout policy, and restart recovery.
   [`vmd/power_recovery.go`](../internal/vmd/power_recovery.go) scans for work
   every second; [`reconcile/background.go`](../internal/reconcile/background.go)
   independently schedules exact-machine and full-directory reconciliation.
   [`app/power.go`](../internal/app/power.go) already routes ordinary power
   actions through typed services, so the problem is overlapping orchestration,
   not entirely duplicated implementations. A new cancellation or priority rule
   must be checked against both workers and lifecycle recovery. Move power
   operation admission and recovery into one application-owned power service;
   retain binding authentication and wire encoding at the transport boundary.

2. **High: preparation is not a clear mutation boundary.**
   [`app/stack.go`](../internal/app/stack.go), especially `prepareUp` and
   `prepareDevices`, can build images, reconcile state, ensure a managed SSH
   identity, and prepare device instances before all later machine checks finish.
   [`device/service.go`](../internal/device/service.go) shows `Ensure` creating
   artifacts and inserting a device record. An error in later validation can
   therefore follow successful preparation effects. This does not establish a
   leak: device-only declarations are intentionally discoverable and removable.
   It does mean “prepare” cannot safely be treated as a pure preview. Separate
   artifact materialization, snapshot/planning, and apply. Preserve existing
   command behavior while making every preparation effect and its owner explicit.

3. **Medium-high: composition can drift between normal execution and recovery.**
   [`app/runtime.go`](../internal/app/runtime.go) builds the normal service graph;
   [`app/live.go`](../internal/app/live.go) separately assembles recovery services,
   media cleanup, device checks, and stack teardown. In
   [`lifecycle/machine_service.go`](../internal/lifecycle/machine_service.go),
   `SetStartCheck` updates four copies of transition dependencies. This is a
   concrete maintenance trap: a future launch path can omit a required check.
   Construct one validated immutable machine dependency bundle and reuse one
   resource composition function for command, BMC, and recovery scopes.

4. **Medium: a machine snapshot couples intent, execution, and presentation.**
   [`domain/machine.go`](../internal/domain/machine.go) combines configuration,
   storage locations, runtime identity, probes, pending boot selection, restart
   intent, and JSON tags. [`backend/backend.go`](../internal/backend/backend.go)
   passes this broad value to runtime operations. Adding a machine feature
   touches persistence codecs, providers, comparisons, and output consumers.
   Introduce internal `MachineSpec`, `MachineRuntime`, and `MachineObservation`
   boundaries incrementally. Keep the existing public JSON representation through
   an explicit projection; do not silently change it by restructuring internals.

5. **Medium: stack compatibility decisions reach application orchestration.**
   `prepareUp` branches on format versions 0.1 through 0.5 while resolving images
   and preparing resources. The stack runtime and store interfaces also span many
   resource families. Normalize each accepted format into one internal stack
   representation with explicit compatibility policy, then plan from it. Merely
   renaming packages or introducing a universal resource interface would leave
   the underlying policy branching intact.

6. **Medium: protocol simplicity trades against reuse.**
   [`vmd/protocol.go`](../internal/vmd/protocol.go) transmits arguments and the
   invocation environment; [`cli/cli.go`](../internal/cli/cli.go) implements
   `RunDaemonCommand`. This preserves CLI streams and working-directory semantics
   cheaply, but a second frontend would inherit command syntax or require another
   adapter. Keep this transport initially. Introduce typed requests only where a
   real additional caller needs them, using existing application operations.

The operation claims and process identity checks are strengths to preserve.
[`state/operation_claim.go`](../internal/state/operation_claim.go) protects
external effects as well as catalog writes, including the separate privileged
process case. A SQL transaction alone cannot replace that protection.
[`action/do_default.go`](../internal/action/do_default.go) is deliberately a
direct-call effect boundary; recovery instrumentation is separate from production
execution. Avoid turning that small testing mechanism into an accidental workflow
engine.

**Three contrasting designs**

| Layer | A — Explicit application services | B — Durable operation engine | C — Desired-state controller |
| --- | --- | --- | --- |
| Product contract | Commands perform bounded work; detached resources survive requests | Commands submit persistent operations and optionally wait | Commands change desired state; controllers converge actual resources |
| CLI / API | Existing CLI, typed service calls; retain argv IPC initially | Submit/query/cancel operation API; CLI follows operation events | Apply desired generation, inspect status, wait for observed generation |
| Application | Machine, stack, power, image services own workflows | Admission validates; typed handlers execute persisted operations | Admission validates spec; controllers decide next actions |
| Stack layer | Normalize → materialize inputs → plan → apply | Stack apply is a parent operation with durable child dependencies | Stack expands into owned resources with dependency conditions |
| Lifecycle | Explicit transition methods and resource-specific recovery | Versioned operation phases plus restartable handlers | Reconcile desired generation against observed runtime |
| Concurrency | Stack and machine claims, explicit lock order | Per-resource executor plus durable active-operation constraints | Per-resource work queue plus generation checks and operation claims |
| Persistence | SQLite snapshots and targeted restart/teardown intents | SQLite snapshots plus operations, steps and completion/event records | SQLite desired specs, status, generations and deletion state |
| Providers | Typed prepare/execute/observe/cleanup capabilities | Same capabilities; handler resolves uncertain step outcomes | Observe/apply capabilities; repeated execution must converge |
| Devices | Narrow scoped power, boot, event and filesystem capabilities | Device requests submit authorized operations | Device signals update observations or admitted intent |
| Images / library | Build/pull as explicit workflows; pinned artifact references | Artifact build/transfer operations with independent progress | Artifact jobs publish readiness; VM controller consumes pinned output |
| Diagnostics | Request diagnostic plus recovery warning and causal context | Operation ID, phase, terminal diagnostic, bounded event history | Conditions and last failure keyed by resource generation |
| Testing | Existing unit and recovery matrix plus entry-path parity | Crash/resume every phase, replay compatibility, deduplication | Event reorder, stale generations, resync, convergence and deletion races |
| Operational cost | One binary, one daemon, one database per state directory | Same deployment, substantially more execution machinery | Same deployment possible, broader always-running control policy |

These are alternatives for ownership and execution, not three independently
composable frameworks. All can keep QEMU, SQLite, host-local state, and explicit
placement. None requires microservices or a Kubernetes dependency.

**A — Recommended implementation: make ownership explicit**

Keep `app` as the typed use-case boundary; let `lifecycle` own machine effects
and transition recovery. Move power admission/workers into an application-owned
resource package (for example `internal/power`), with no import of `vmd` or `cli`.
The executable's composition layer wires transports to these services. Keep
provider adapters in `clients`; orchestration stays outside it.

Proposed internal seams, not complete compiling declarations:

```go
// Pure planning consumes already materialized metadata and a state snapshot.
func PlanStack(spec NormalizedStack, snapshot StackSnapshot) (StackPlan, error)

// Apply owns claims and checks that the snapshot preconditions still hold.
func (s StackService) Apply(ctx context.Context, plan StackPlan) (StackResult, error)

// Both foreground and recovery paths receive the same validated dependencies.
func NewMachineService(deps MachineDependencies) (*MachineService, error)

// The transport authenticates the peer; the service enforces target authority
// and owns durable acceptance, supersession and worker recovery.
func (s PowerService) Submit(ctx context.Context, principal Principal,
    request PowerRequest) (PowerOperation, error)
```

Materialization remains an explicit preceding stage because image/device metadata
may be unavailable until a build or pull completes. Record which artifacts are
cache-owned and which declarations belong to a stack. Report completed preparation
when a later stage fails. The pure planner never creates resource identities on
disk, launches guests, or reconciles runtime state.

The first slice should extract existing BMC operation policy unchanged, reuse the
machine constructor in recovery, and add entry-path parity cases. Retain existing
SQL records and wire formats. Then extract stack normalization/planning with
snapshot preconditions, initially using the existing stale-state checks rather
than inventing a generation migration in the same change.

For machine start, the owner retains this sequence: claim the machine; validate;
prepare networking and persist the launch locator; launch; persist complete
process identity; acknowledge. Recovery observes exact identity before choosing
cleanup or completion. Existing restart and media boot exceptions remain explicit.
Do not make successful detached VM lifetime depend on the request context.

The cost is that each resource still needs its own recovery logic. That is an
acceptable trade while workflows remain relatively few and their semantics differ.
Success means a new launch prerequisite is wired once, and CLI/BMC/recovery tests
prove that all launch paths enforce it.

**B — Alternative implementation: operations become durable resources**

Introduce an internal operation service backed by SQLite. A proposed record has
`id`, `kind`, `handler_version`, `target_id`, `phase`, `status`, `deadline`,
`idempotency_key`, and sanitized terminal diagnostics. These are database/API
design sketches, not proposed stack YAML fields. Persist a resource's new intent
and its admitted operation atomically. Represent queued, running, succeeded,
failed, cancel-requested and superseded states explicitly.

```go
func (s OperationService) Submit(ctx context.Context, request SubmitRequest) (Operation, error)
func (s OperationService) Cancel(ctx context.Context, id OperationID) error
func (h RestartHandler) Advance(ctx context.Context, op Operation) (Transition, error)
func (h RestartHandler) Recover(ctx context.Context, op Operation) (Transition, error)
```

A restart handler progresses through stop-requested → stopped → launch-prepared
→ launched → acknowledged. A crash between effect and commit requires observation
of the machine generation and exact process identity. Never promise exactly-once
external execution: a durable step record cannot establish whether a lost QMP
acknowledgement means the guest executed. Retain uncertain media-boot outcomes.

Cancellation is a recorded request interpreted at handler-defined safe points;
it cannot simply delete the operation. Explicitly distinguish client disconnect,
daemon shutdown, and user cancellation. Preserve existing foreground disconnect
semantics through an adapter instead of making every submitted operation survive.
Long-lived shell/console/log streams remain sessions, not queued jobs.

Workers retain cross-process claims while privileged direct execution exists.
Persist admission before acknowledgement; scan unfinished operations on startup;
use a durable completion/event sequence if clients must reconnect without missing
progress. Bound and redact event storage. Old handler versions must remain readable
until their operations finish, or upgrades must require a drain.

Pilot this with existing BMC power operations, then restart and stack teardown.
Use one authoritative record per migrated operation; avoid a new engine journal
and an old independently writable intent both claiming authority. Keep adapters
for old data during the migration. Adopt this design if resumable multi-step
operations and reconnectable progress become a central product requirement.

Its cost is substantial: handler versioning, persistent cancellation, admission
deduplication, event retention, and recovery are new product mechanisms. The
existing action fault-injection layer can test handlers without becoming their
production scheduler.

**C — Alternative implementation: continuous desired-state convergence**

Separate desired specification from observed status. Track desired and observed
generations. A queue schedules reconciliation by resource ID; reconciliation reads
current state, claims the resource, observes providers, chooses one bounded effect,
and saves status only if its generation remains applicable.

```go
func (s MachineController) Reconcile(ctx context.Context, id MachineID) (Requeue, error)
func Decide(spec MachineSpec, observed MachineObservation) (NextAction, error)
```

Stack ownership produces resource dependencies. Deletion records intent before
cleanup; resource removal finishes only after owned effects are gone. This extends
the useful pattern already present in stack teardown. Dependency wakeups need a
periodic rescan fallback so a lost in-memory event cannot strand a resource.

Runtime exits are observations. Whether a stopped guest restarts is explicit
policy. Blindly interpreting desired `running` as permission to restart changes
the current contract, which does not restart unexpectedly exited VMs. One-shot
restart, reset, and boot-media consumption still need durable operation records;
they cannot safely be encoded as a boolean desired state. Thus this design does
not eliminate operation machinery.

Builds and transfers are finite artifact jobs; readiness conditions refer to
immutable outputs. Device workers publish scoped events and use admitted commands;
they do not directly write machine status. Network pairing remains explicit and
host-local; this design alone supplies no distributed scheduler or authority.

First run a read-only controller alongside existing observation to compare its
decisions. Then migrate one resource family with one writer at a time. Before
enabling actuation, approve the precise restart, disconnect, deletion and drift
policies. Any new or reinterpreted stack fields require a separate exact YAML
proposal and compatibility decision under repository guidance.

Choose this only if the product should continuously maintain labs, repair drift,
and present convergence status. It is the highest-risk option for the current
explicit-command product because its natural behavior differs from today's
lifecycle contract.

**Cross-cutting boundaries to settle regardless of design**

| Concern | Concrete implementation rule |
| --- | --- |
| Authority | CLI, authenticated BMC peers and device bindings enter typed services with explicit authority; recovery consumes previously authorized durable intent. Never infer authorization from an observed runtime. |
| Privilege | Preserve explicit privileged host operations. Retain compatibility file claims until the separate privileged writer is deliberately redesigned. |
| Locking | Document the actual ordering of state-access, stack, power-target and machine claims; characterize existing paths before changing it. Never hold a SQL transaction through guest shutdown or a build. |
| State | Keep SQLite. Move persistence details behind consumer-owned interfaces where it reduces coupling; avoid generic repositories that hide the required atomic updates. |
| Providers | Effects with uncertain outcomes need explicit observation methods. Keep process identity and resource generation in provider requests; do not retry an ambiguous effect solely because it returned an error. |
| Device SDK | Keep ABI, package compatibility and scoped capabilities separate from internal machine snapshots. Native device models execute in QEMU, so their crash boundary differs from daemon service code. |
| Images | Separate catalog/name movement, immutable artifact storage, build execution and registry transfer. Preserve pinned machine references and backing-chain ownership during cleanup. |
| Library / examples | Keep guest software, DPF/NICo composition and behavioral shims outside core lifecycle policy. Admit core features through general capabilities and core-owned fixtures. Separate repositories only when ownership or releases justify the extra coordination. |
| Errors | Providers classify and wrap causes; services own retry decisions; adapters render once. Preserve exact output and redact credential-bearing context from logs and stored events. |
| Verification | Retain normal-build tests and recovery-instrumented tests. Add crash/concurrency cases for changed ownership; use the disposable outer VM workflow for checkout-built runtime acceptance. |

**A reviewable implementation sequence**

1. Document the power/start ownership map and characterize existing entry paths:
   ordinary start, stack start, BMC restart, daemon restart recovery, device chip
   power, force supersession, and foreground disconnect. Assert durable/external
   outcomes and exact diagnostics, not package names.
2. Extract the BMC operation service and share resource construction. Keep behavior,
   protocol and state schema stable. Require the same start checks and media cleanup
   dependencies in every composition path.
3. Extract stack format normalization and a pure planner. Keep materialization
   explicit. Demonstrate that planning performs zero provider/state mutations and
   that apply rejects stale prerequisites before acting on them.
4. Narrow machine/provider inputs and add explicit output projections at touched
   boundaries. Preserve existing CLI JSON and stack compatibility with fixtures.
5. Reassess design B after these changes: choose it if persistent operations still
   duplicate admission/recovery mechanisms across several resource families. Choose
   C only after deciding that autonomous convergence is a product goal.

For each implementation slice, use the existing host-safe test and recovery
workflows; run race checks when concurrency changes. Real daemon, state migration,
QEMU or nested-runtime changes need the repository's disposable VM acceptance
workflow and cleanup. This review changed documentation only and did not run tests
or real VM operations. The next decision is which execution model to pursue; a
wholesale rewrite is not needed to begin reducing the current ownership overlap.
