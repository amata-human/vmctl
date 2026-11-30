<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Mutation actions and recovery matrix

Status: in progress

Priority: MEDIUM

## Motivation

`vm` already tests important recovery paths, but hand-selected failures do not
prove that every durable or external mutation can be interrupted and retried.
The action layer makes those effect boundaries mechanically observable without
turning services into a workflow engine.

In a normal build, `action.Do` validates its description and immediately runs
the effect. A `recoverytest` build can attach a controller that observes the
same boundary and returns an injected error before or after it. An after error
models the important ambiguous case where the mutation completed but its
acknowledgement was lost.

Every interrupted command must end in one of these states:

- no mutation occurred;
- the completed prefix was safely compensated; or
- durable and external state remains inspectable and converges through the
  documented retry or reconcile operation.

## Scope

- Mark every durable or external mutation with a described action boundary.
- Discover action plans from mutating CLI scenarios in the current build.
- Inject errors before and after every discovered occurrence.
- Recursively discover failure-only cleanup plans to depth three.
- Compare canonical durable, filesystem, process, and simulated external state
  after retry or reconciliation.
- Share scenarios and oracles across dry, scripted-adapter, host, L1, and crash
  test tiers where their dependencies permit it.
- Maintain explicit custom cases for failure modes that automatic single-action
  discovery cannot represent.

## Non-goals

- Replacing domain services with a workflow or saga engine.
- Moving ordering, compensation, or retry policy into `internal/action`.
- Treating observation, validation, rendering, or diagnostic output as a
  mutation.
- Persisting stable action IDs or coupling tests to source lines.
- Claiming that one successful trace covers conditional behavior.
- Exploring the complete combinatorial product of unrelated simultaneous
  failures.
- Compiling fault control, arbitrary plugins, or controller transport into the
  production binary.

## Proposed CLI and data model

The production API is intentionally small:

```go
func Do(ctx context.Context, description string, effect func() error) error

func DoValue[T any](
    ctx context.Context,
    description string,
    effect func() (T, error),
) (T, error)
```

Every call requires a non-empty, human-readable description such as `create
network export veth`, `publish immutable image artifact`, or `update machine
state`. The description explains the effect in a trace and a test failure. It
is not a permanent identifier and must not contain a resource name, path,
command arguments, credentials, or other runtime data.

Recovery tests target an action occurrence by its ordinal in a freshly
discovered plan. Plans are rediscovered from the current code before injection,
so adding, removing, or reordering actions does not silently retarget a checked-
in ID. A refactor changes the observed plan and therefore the cases generated
from that plan; descriptions remain useful diagnostics rather than test keys.

The wrapper belongs at the mutation boundary:

- one typed shell-client command;
- one QMP or other protocol mutation;
- one process start, signal, or termination;
- one durable SQLite transaction;
- one atomic managed-file publication or removal; or
- one remote registry mutation.

Read-only observation, validation, rendering, diagnostic output, and temporary
in-memory changes do not emit actions. Staging-file mechanics normally remain
inside one atomic publication action; exposing every `chmod`, `write`, and
`fsync` would produce noisy plans without adding an independently recoverable
state. A method with multiple independently recoverable effects must expose
multiple actions or have a custom test case documenting why it cannot.

Dry clients emit actions at the corresponding semantic effects. They do not
need to copy a live adapter's incidental implementation details.

## Build isolation

Controller registration, tracing, and fault injection exist only behind the
`recoverytest` build tag. The ordinary binary contains the direct-call action
implementation and no controller transport, pause hook, or externally
controllable fault surface.

The controlled implementation can:

| Decision | Phase | Result |
| --- | --- | --- |
| advance | before or after | Continue normal execution. |
| error | before | Return an injected error without running the effect. |
| error | after | Run the effect, then return an injected ambiguous error. |
| pause | before or after | Wait for the test owner to advance or terminate the process. |

Trace events contain only the action description, phase, occurrence, and
whether the effect returned an error. They never include environment values,
secrets, stdin, or raw subprocess arguments.

## Discovery and recovery loop

A scenario supplies CLI arguments, a fresh fixture, and a canonical outcome
oracle. The fast tier uses real temporary SQLite and managed files with
stateful dry clients. Kernel- or process-sensitive variants run in an L1 host.

For each scenario, the harness:

1. Runs the command with every action advanced and records the successful
   outcome and ordered plan.
2. Recreates the fixture for each discovered occurrence and injects an error
   before that action.
3. Constructs a fresh CLI or daemon over the resulting state and retries the
   identical operation without injection.
4. Requires convergence to the baseline or to an explicitly declared safe
   terminal state.
5. Repeats the case with an after-effect error.
6. Adds actions reached only through cleanup or recovery to the discovery work
   queue.

Cases at the same discovery depth run in parallel, bounded to eight concurrent
fixtures. The harness waits for the complete depth before deriving and running
the next depth, so failure-only action discovery remains breadth-first and no
descendant is scheduled from an incomplete trace.

Recursive discovery stops at a maximum depth of **3**. Depth zero is the normal
successful plan; each reproduced parent failure adds one level. A trace that
would require depth four is reported as an explicit coverage gap and must be
handled by a custom case or an intentional future increase. It is never
silently treated as covered.

Exact action history may differ during idempotent retry. The oracle compares
canonical durable and simulated external state, liveness, owned artifacts,
leaks, and the final command result.

## Portable test tiers

The same scenario and oracle model should support several non-exclusive tiers:

- stateful dry clients for the fast exhaustive matrix;
- scripted live adapters for exact command and protocol construction;
- host tests for safe local filesystem and subprocess behavior;
- L0 functional acceptance for namespaces, AppArmor, QEMU, and other kernel
  effects; and
- hard process termination for crash windows that a returned Go error cannot
  represent.

Promotion changes the fixture and adapter set, not the action descriptions or
the recovery invariant.

## Custom test cases

Automatic single-action discovery is the default, not the whole strategy.
Hand-authored cases live alongside generated cases and are required when one
action can leave several materially different broken states or when a normal
trace cannot reach the important branch.

Use a custom case for:

- partial protocols with multiple internal mutation points, such as QEMU NIC
  hotplug across `netdev_add`, `device_add`, and compensating removal;
- concurrency, races, lock loss, cancellation, or daemon restart;
- a hard crash between a filesystem publication and its durable-state commit;
- data-dependent branches that the successful fixture does not reach;
- symlink, ownership, corruption, quota, or disk-full failures;
- remote systems that may accept only part of a request; and
- combinations selected from production incidents or code review rather than
  the full combinatorial product.

Each custom case records:

| Field | Requirement |
| --- | --- |
| Name | Stable human test name. |
| Scenario | User operation and relevant initial state. |
| Trigger | Exact injected condition or process interruption. |
| Possible states | Materially different partial outcomes being modeled. |
| Oracle | Durable, external, ownership, liveness, and leak invariants. |
| Recovery | Retry, reconcile, inspect, or explicit operator action. |
| Tier | Dry, scripted adapter, host, L1, or crash test, with rationale. |

Remaining initial custom-case candidates are registry tag publication with a
lost acknowledgement, hard process termination between publication and its
durable catalog update, and network destruction when runtime cleanup fails and
catalog restoration is itself interrupted. The last case needs a durable
cleanup locator or tombstone; an in-process retry loop cannot make repeated
restoration failure recoverable.

## Implementation phases

1. Establish the direct and tagged `action.Do` contract with mandatory
   descriptions.
2. Prove action discovery, fail-before, fail-after, retry, and convergence on
   the network-export vertical slice.
3. Instrument typed live and dry clients, durable state transactions, managed
   filesystem publication, and direct process effects.
4. Extract the matrix loop into a reusable scenario runner and add its
   depth-three discovery work queue.
5. Add scenario registration for every mutating CLI command and reject
   read-only scenarios that emit an action.
6. Define canonical oracles for every stateful dry client and managed artifact
   family.
7. Add a source architecture test that flags unreviewed low-level mutation
   calls outside an action boundary.
8. Implement owner-only subprocess controller transport and hard-crash cases.
9. Add the initial custom cases above, then add incident-derived cases without
   removing generated coverage.
10. Promote process- and kernel-sensitive scenarios into the L1 harness.

## Verification strategy

- Default tests prove each action runs once and preserves its value or error.
- Both builds reject blank descriptions.
- Recovery tests prove before errors skip effects and after errors retain
  completed values as ambiguous results.
- Every generated case uses a fresh fixture and a fresh retrying client or
  process.
- Failure-only plans are explored to depth three and deeper gaps fail visibly.
- Read-only commands run with a rejecting controller and emit no actions.
- `go test -race ./...`, `go vet ./...`, and `just build` gate the broad
  instrumentation refactor.

## Acceptance criteria

- Every durable or external mutation crosses one described action boundary.
- Corresponding live and dry semantics appear at the same useful granularity.
- No production build exposes fault-control behavior.
- Every mutating CLI scenario has a discovered plan and canonical oracle.
- Every discovered occurrence passes fail-before, fail-after, and clean retry.
- Custom cases cover multi-state mutations and non-returned-error failure
  modes.
- Recovery converges without leaking unowned files, processes, namespaces,
  TAPs, ports, credentials, or remote state.

## Risks

- Broad actions can conceal partial states; tiny mechanical actions can make
  plans meaningless. The boundary must remain independently recoverable and
  semantic.
- One successful trace cannot enumerate conditional behavior; scenario
  fixtures and custom cases remain mandatory.
- Recursive failure discovery grows quickly, hence the explicit depth-three
  bound and tier budgets.
- After-effect failures can cause unsafe compensation if code assumes no
  mutation occurred.
- Dry-client fidelity can drift from live behavior unless both are reviewed at
  the same semantic boundary.
- Exhaustive runs can become slow; fast dry coverage and selected L1 promotion
  must remain separate.

## Unresolved decisions

- Whether the owner-only subprocess controller uses a Unix socket or inherited
  file descriptors.
- Which CLI scenario branches gate fast CI and which run in slower scheduled
  tiers.
- How the source architecture check represents reviewed atomic-publication and
  staging helpers without becoming a permanent bypass list.
- Which custom cases require hard process termination in addition to returned
  before/after errors.
- Whether depth-four coverage gaps fail every CI run or a dedicated exhaustive
  job once the scenario registry is complete.
