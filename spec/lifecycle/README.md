<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Machine lifecycle model

The production boot lifecycle now uses a deterministic Go core. A breadth-first
explorer executes that same core and exports its reachable graph for independent
TLA+ property checks. SQLite and provider integration retain their own tests.

## Production boot core

[`boot_core.go`](../../internal/lifecycle/boot_core.go) exposes a package-private
state/event interface:

```go
stepBoot(machine domain.Machine, event bootEvent) (bootDecision, error)

type bootDecision struct {
    Machine domain.Machine // proposed next saved state
    Action  bootAction
}
```

Events represent start/restart acceptance, joining or forcing accepted intent,
runtime preparation, entering launch, the execution fence, runtime observation,
execution completion, confirmed-absence cleanup, explicit cancellation, original
runtime shutdown, and stop finalization. Inputs include immutable intent and
generation identities, expected runtime snapshots, provider observations, and a
supplied timestamp. The core has no store, context, clock, randomness, or I/O.

Actions are `done`, `save`, `prepare`, `observe`, `shutdown`, `resume`, `commit`,
and `release`. `applyBoot` applies successful proposals inside the existing
focused SQLite transactions. `MachineService` and `transitionService` execute
effects, retain claims, apply deadlines, validate media authority, and re-read
state when a write's acknowledgement is uncertain. Runtime locators and intent
payloads are copied before modification; rejected events leave inputs intact.

```mermaid
flowchart LR
    Input[Saved machine and event] --> Core[stepBoot]
    Core --> Proposal[Next saved state and action]
    Proposal --> Shell[Machine service and transaction callbacks]
    Shell --> Save[(Persist under the machine claim)]
    Save --> Effect[Execute provider effect]
    Effect --> Observation[Result or fresh observation]
    Observation --> Input
```

The service uses the reducer for boot admission, preparation and launch writes,
execution fencing and completion, accepted-runtime recovery, cancellation,
restart shutdown completion, and stopped-state updates. Authentication, BMC
admission, operation scheduling, and generic resource orchestration remain in
their existing owners.

## Exhaustive validation of the Go core

[`TestBootCoreExhaustive`](../../internal/lifecycle/boot_core_test.go) explores
operation orderings automatically; it contains no list of operation scenarios.
It supplies a finite alphabet of requests and environmental outcomes and calls
production `stepBoot` for every catalog decision. Run from the repository root:

```sh
go test ./internal/lifecycle -run '^TestBootCoreExhaustive$' -v -count=1
```

The exploration closes the reachable graph with two unique boot intent IDs,
two runtime generations, and two setting IDs. Settings cover disk/network and
once/persistent lifetimes. Inputs include force upgrades, cancellation, paused
launch, guest exit, daemon loss/recovery, client disconnect/reconnect, unknown
observations, invalid identities, and delayed results using previous intent and
generation IDs. IDs are never reused. Rejected events and failed writes preserve
the current state; committed writes with lost acknowledgements have the same
durable successor as acknowledged writes.

Each edge is checked for input purity, stale intent/generation writes, immutable
reservations, selection preservation, completion/cancellation exclusion, process
ownership, and lack of automatic boot replay. Valid start/restart requests must
also be admitted; rejecting every request cannot satisfy the checks. Breadth-first search retains parent
edges so a failure reports a shortest discovered sequence. Every reached pending
state is also run through a generic fault-free recovery interpreter using the
production selector. It must commit an executing boot, with no new user request,
after restoring daemon availability. That interpreter can allocate fresh IDs
beyond the search budget so the budget itself cannot prevent recovery.

The current run exhausts **32,166 states**, **156,932 edges**, and **296,939 core
calls**, including **192,041 rejected calls**. All **24,612 pending states**
complete under the recovery assumptions. The explorer fails explicitly if its
state budget is exceeded; it never treats a truncated search as success.

Two temporary Go compiler overlays demonstrated counterexamples without editing
the checkout: removing intent fencing permits `accept -> cancel -> save prepared
runtime`; removing matching-selection consumption loses a newer setting during
completion. The post-resume identity regression also fails when its recheck is
removed. Those failures exercise actual production code, not edited trace data.

### Check the generated Go graph with TLC

With Java, Python 3, Go, and `TLA_TOOLS_JAR` set to the tools JAR, run:

```sh
python3 spec/lifecycle/check_go_core.py --tools-jar "$TLA_TOOLS_JAR"
```

The runner exports the full graph from Go using `VM_BOOT_CORE_GRAPH`, generates
numeric TLA+ input tables, and runs [`CoreGraph.tla`](CoreGraph.tla) with
[`CoreGraph.cfg`](CoreGraph.cfg). Its `Next` relation consists of the generated
Go edges. There is no second handwritten transition algorithm. TLA+ independently
checks completion fences, resolved intents, selection consumption, immutable
reservations, monotonic force policy, boot replay, saved process ownership, and
preservation across daemon/client loss. Initialization caches immutable input
tables in TLC value slots before workers start; no transition changes the tables.

TLC exhausted **32,166 states and 147,570 distinct edges** in about two seconds.
The Go edge count includes duplicate successors from different attempted events;
the TLC adjacency tables deduplicate them. A temporary exported-graph mutation
that consumes a newer selection is rejected by `NewerSelectionSurvives`, checking
the independent TLA+ oracle as well as the Go assertions.

The graph, generated module, and live TLC log stay in a new temporary directory.
Use `--output /path/to/new-directory` to select a durable location. Parser errors,
timeouts, or property violations fail the command. The ordinary Go suite needs
no Java installation.

### Validation boundary

This is exhaustive exploration of the production reducer under a finite input
alphabet and an explicit environment abstraction. The state key includes the
varying control fields, external process state, cached observation, allocation
budgets, and property history. Other machine fields and provider metadata are
fixed. If a new decision depends on another varying field, extend the state key
and input alphabet. Media contents/authority, OS scheduling, locks, actual QEMU
behavior, SQLite crash durability, and the complete I/O shell are outside this
finite graph. Failed writes are modeled as unchanged durable state; uncertainty
is modeled by losing an acknowledgement after persistence.

The recovery check assumes no new requests, successful writes and providers,
exact process identity/absence evidence, and no subsequent process exits. The
full graph has no fairness assumption and TLC makes no general liveness claim.
This does not prove every execution of the Go binary or establish refinement
against the standalone design model.

## Standalone design model

[`MachineLifecycle.tla`](MachineLifecycle.tla) and the diagrams below remain the
higher-level design model. Some boundaries are coarser: for example, its stop
admission combines cancellation and entering cleanup, while production now
exposes them as separate reducer steps. The standalone model and sampled adapter
trace checks are supplementary; the generated Go graph is the core check above.

## Lifecycle diagram

[PNG overview of the state dimensions](MachineLifecycle.png).

Nodes combine several fields for readability. `Accepted`, `Executing`, and
`Obstructed` are conceptual conditions, not additional `MachineState` values.
QEMU can execute while the saved machine still says `stopped`.

```mermaid
stateDiagram-v2
    [*] --> Stopped
    Stopped --> Accepted: AcceptStart / save immutable boot intent
    Accepted --> Prepared: Prepare / save new runtime generation
    Prepared --> Launching: MarkLaunching / save phase
    Launching --> PausedLaunch: SpawnPaused / create QEMU with CPUs paused
    PausedLaunch --> Executing: ResumeExecution / check intent and generation
    Executing --> Running: CommitExecution / atomic saved completion
    Running --> Frozen: Freeze
    Frozen --> Running: Unfreeze

    Running --> RestartAccepted: AcceptRestart / reserve boot and original generation
    Frozen --> RestartAccepted: AcceptRestart
    RestartAccepted --> Cleaning: BeginRestartShutdown / retain boot intent
    Cleaning --> Absent: StopProcess or observed guest exit
    Absent --> Accepted: FinishCleanup / pending boot remains
    Absent --> Stopped: FinishCleanup / no pending boot

    Accepted --> Stopped: AcceptStop / cancel accepted intent
    Prepared --> Cleaning: AcceptStop / cancel accepted intent
    Launching --> Cleaning: AcceptStop
    PausedLaunch --> Cleaning: AcceptStop
    Executing --> Cleaning: AcceptStop
    Running --> Cleaning: AcceptStop
    Frozen --> Cleaning: AcceptStop
    RestartAccepted --> Cleaning: AcceptStop / cancel restart intent

    Prepared --> Accepted: RetryAbsent / confirmed process absence
    Launching --> Accepted: RetryAbsent / confirmed process absence
    PausedLaunch --> Launching: GuestExit / process disappears
    Executing --> Launching: GuestExit before completion / intent remains
    Running --> Exited: GuestExit / saved state temporarily remains running
    Frozen --> Exited: GuestExit
    Exited --> Cleaning: ReapExited / no boot replay

    Accepted --> Obstructed: ObserveObstruction
    Prepared --> Obstructed: ObserveObstruction
    Launching --> Obstructed: ObserveObstruction
    PausedLaunch --> Obstructed: ObserveObstruction
    Obstructed --> PendingPhase: ResolveObstruction / retain saved phase
    PendingPhase --> Accepted: phase none
    PendingPhase --> Prepared: phase prepared
    PendingPhase --> Launching: phase launching, process absent
    PendingPhase --> PausedLaunch: phase launching, process paused
    Obstructed --> Cleaning: AcceptStop / runtime exists
    Obstructed --> Stopped: AcceptStop / no runtime

    note right of Executing
        QEMU executes before SQLite commits running state.
        Recovery can complete this same generation.
        A pre-commit exit can cause another attempt.
    end note
    note right of Running
        Completion clears boot intent and consumes only
        the reserved, still-current one-shot setting.
        Later guest exit does not authorize restart.
    end note
```

Daemon and client lifetimes are independent of those nodes:

```mermaid
flowchart LR
    Up[Daemon available] -->|Crash| Down[Daemon unavailable]
    Down -->|RecoverDaemon| Up
    Connected[Client connected] -->|Disconnect| Disconnected[Client disconnected]
    Disconnected -->|Reconnect| Connected
    Saved[(Saved machine and boot intent)] --- QEMU[Detached QEMU process]
    Down -. preserves .-> Saved
    Down -. does not kill .-> QEMU
    Disconnected -. preserves .-> Saved
```

A daemon crash can occur between model actions. It clears the cached execution
ticket and preserves the process and saved state. Recovery uses the same guarded
steps as foreground execution. Failed calls and unavailable observations can
leave state unchanged; only confirmed absence permits `RetryAbsent`.

## Model state

[`MachineLifecycle.tla`](MachineLifecycle.tla) uses one record, `s`, for these
independent dimensions:

| Dimension | Meaning |
| --- | --- |
| `state` | Saved machine state: stopped, running, frozen |
| `phase` | Saved runtime phase: none, prepared, launching, running, cleaning |
| `generation` | Most recently allocated runtime generation; retained as a history counter after cleanup |
| `process` | Actual process: absent, paused, executing |
| `intent`, `original` | Accepted boot identity and original generation for restart |
| `setting`, `reserved` | Current one-shot setting and selection identity captured by the boot |
| `blocked` | Obstruction retaining intent for inspection and explicit resolution |
| `daemon`, `client` | Availability independent of boot intent |
| `ticketIntent`, `ticketGeneration` | Cached identities required to match before execution or completion |
| `completed`, `cancelled`, `consumed` | Specification history for safety checks; not proposed database fields |
| `nextIntent`, `nextSetting` | Bounded identity allocation for model checking |

Numeric identities stand in for unique identifiers. A selection change creates
a new identity even if its boot source is identical. Counters never wrap, so old
observations cannot become current again through identity reuse.

## Checked properties

The configuration checks these invariants and temporal safety rules:

- Completed and cancelled intents are inactive and never overlap.
- A pending launch has intent, and every saved runtime has a generation.
- A process cannot exist without a saved runtime in this abstraction.
- A running or frozen catalog entry has a running or cleaning runtime record.
- A consumed one-shot setting cannot remain current.
- Client disconnection preserves boot intent.
- Completing a boot preserves a different, newer setting.
- Creating a process requires active intent that has not completed or cancelled.
- Resuming launch execution and committing completion require matching cached
  intent and generation identities.

Saved state can lag external reality. For example, `state = running` does not
imply `process = executing`: a guest can exit at any time. Likewise, launch
execution can precede saved `running` state.

## Abstractions and decisions still to review

1. **One machine and serialized controller steps.** Atomic actions abstract the
   per-machine claim and its rechecks. Cached tickets can become stale, but there
   are no independently scheduled workers or lock owners. Races inside a Go
   operation need a more detailed model before making concurrency claims.
2. **Stop admission combines steps.** `AcceptStop` clears intent and marks an
   existing runtime as cleaning in one action. Go performs separate steps under
   the claim. Crashes between those writes must be expanded before checking
   implementation conformance. Disconnected graceful stop is not modeled
   separately from kill.
3. **Launch and cleanup omit resource details.** Networking, filesystem effects,
   device/media authority, transport recovery, exact process identity, orphaned
   runtimes, and durable BMC operation status are omitted. Process identity is
   assumed trustworthy for the selected generation. `FinishCleanup` abstracts
   successful resource release and final save.
4. **No independent pending launch worker.** Spawn and resume happen at action
   boundaries. Delayed subprocess creation after a daemon crash or cancellation
   needs a separate actor in a later model.
5. **Selections are one-shot identities.** Disk/network/media payloads and
   persistent settings are omitted. Cancellation retains the current selection;
   only successful completion consumes a matching one-shot setting.
6. **Execution is not exactly once.** If QEMU executes and exits before completion
   commits, confirmed absence permits retry. The no-replay rule begins at
   committed completion, not the first CPU instruction.
7. **Safety only.** No fairness or eventual-completion claim is checked. Repeated
   crashes, unresolved obstructions, and failures may prevent progress forever.
   Allocation stops at the finite configured identity budget rather than reusing
   IDs. Deadlock checking is disabled because exhaustion and quiescence are
   expected. Liveness needs explicit assumptions about recovery scheduling,
   available resources, and failures eventually stopping.

## Run the model

Use Java and the official [TLA+ tools release](https://github.com/tlaplus/tlaplus/releases/tag/v1.7.4).
Keep the JAR and generated state files outside the checkout. TLC checks reachable
states of the configured finite model; it does not check Go code. See the
[TLA+ tools documentation](https://lamport.azurewebsites.net/tla/tools.html).

From this directory, set `TLA_TOOLS_JAR` to the downloaded JAR path and run:

```sh
java -XX:+UseParallelGC -Xmx2g -cp "$TLA_TOOLS_JAR" tlc2.TLC \
  -workers 1 -metadir "$(mktemp -d /tmp/vmctl-tlc.XXXXXX)" \
  -config MachineLifecycle.cfg MachineLifecycle.tla
```

[`MachineLifecycle.cfg`](MachineLifecycle.cfg) explores two boot intent
identities, two runtime generations, and two one-shot setting identities,
including daemon restarts, disconnections, stops, restarts, and guest exits.
Increase constants to explore longer histories. No state constraint prunes
intermediate failures.

## Standalone model validation

TLC 1.7.4 completed the supplied bounds with **6,892 distinct states** and no
property violations. Increasing `MaxIntent` and `MaxGeneration` to 3, while
keeping `MaxSetting = 2`, completed **31,014 distinct states** with no violations.
Both runs exhausted their reachable state queues.

Two deliberately broken temporary copies produced counterexamples: clearing
any current selection at completion violated `NewerSelectionSurvives`, and
removing the launch ticket check violated `FencedExecution`. The checked-in
model retains both safeguards. These checks exercise the specification's
properties, not the Go implementation.

## Sampled adapter trace validation

The trace checker uses the following implementation boundaries. These are
observation points, not generated runtime bindings:

| Model action | Existing code to examine |
| --- | --- |
| AcceptStart, AcceptRestart, shutdown recovery | [`MachineService`](../../internal/lifecycle/machine_service.go) |
| Prepare, MarkLaunching, execution and cleanup | [`transitionService`](../../internal/lifecycle/service.go) |
| Ticket matching before CPU execution | [`checkBootIntent`](../../internal/lifecycle/boot_intent.go) |
| CommitExecution | [`Store.CompleteBoot`](../../internal/state/boot_completion.go) and [`bootselection.Complete`](../../internal/bootselection/option.go) |
| Recovery observation and cleanup | [`machineRecovery`](../../internal/lifecycle/recovery.go) and `recoverRestartRuntime` in `MachineService` |
| Crash boundaries for future test traces | [`action_recoverytest_test.go`](../../internal/lifecycle/action_recoverytest_test.go) |

### Check observed adapter traces

[`TestMachineBootModelTraces`](../../internal/lifecycle/model_trace_recoverytest_test.go)
records saved SQLite state and the dry QEMU client's process state at existing
action boundaries. Its five scenarios cover normal start, interruption before
completion, a lost acknowledgement after completion, a newer one-shot selection
arriving during launch, and guest exit after committed completion. SQLite is
closed and reopened and the service is reconstructed before recovery. The same
runtime generation must complete without another QEMU start.

The Go tests run with the `recoverytest` build tag and need no Java installation.
They export JSON only when `VM_LIFECYCLE_TRACE_DIR` is set. Exported records
contain lifecycle enum values, identities, and availability flags; they omit
machine paths, arguments, credentials, and guest configuration.

From the repository root, run the complete bridge with Python 3, Java, Go, and
the TLA+ tools JAR:

```sh
python3 spec/lifecycle/check_go_traces.py --tools-jar "$TLA_TOOLS_JAR"
```

The runner executes the Go tests, retains their observations and TLC logs in a
new temporary directory, and normalizes opaque identities without changing
their equality. Use `--output /path/to/new-directory` to retain artifacts in a
chosen location. No tool download occurs and no Java dependency is added to the
normal Go suite.

[`TraceConformance.tla`](TraceConformance.tla) checks whether an execution of
`MachineLifecycle` matches every observation in order. Model steps between
observations must preserve the observed fields or produce the next observation.
Two specific intermediate changes are allowed: the paused process inside dry
QEMU's atomic start, and the cleaning phase inside exited-runtime recovery.
Identity counters, history sets, and cached execution tickets remain model
witnesses. The adapter neither invents recorded observations nor duplicates the
transition rules in Go or Python.

This is a reachability query: TLC's `TraceNotReached` invariant is deliberately
violated only when the entire trace has been matched. The runner accepts only
that specific invariant violation and exit code. Exhausting all reachable
states without reaching the end rejects a trace. Parser errors, other property
violations, and timeouts fail the check. The normal model invariants and safety
properties remain enabled during the search.

Three negative controls alter actual exported traces: consume the newer
selection, complete an unlaunched generation, or execute before the launching
phase. Each must have no matching model execution. The first validation matched
all five real traces and rejected all three altered traces.

### Scope of the connection

This establishes that each recorded test trace has a compatible abstract model
execution. It does not prove all Go behaviors conform. Cached gate identities
are not directly observed, so their matching is a model witness rather than
evidence that Go performed the fence. Client and daemon availability remain true
in these traces. Injecting an error and reopening SQLite simulates loss of an
operation/service; it does not kill a real daemon during a transaction or test
SQLite crash durability. The dry client kill simulates guest exit without
launching a host VM.

Next expand the recorded observations to the execution gate and actual process
identity, then add claim ownership and competing stop/restart actors to the
model. Those additions are needed before making claims about stale workers or
force-request preemption. No production behavior, persistent schema, stack YAML,
or generated Go state machine is changed by this bridge.
