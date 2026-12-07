<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Application service boundary

This document defines the boundary between command presentation, application
behavior, and resource providers. The boundary is internal for version 1, but
its typed contracts are the starting point for any future Go SDK extraction.

## Ownership

`internal/cli` is a presentation adapter. It owns:

- command names, flags, aliases, usage validation, and exit-status mapping;
- reading explicitly CLI-shaped inputs such as files, standard input, and
  interactive confirmations;
- converting command values into typed application requests;
- rendering typed responses as stable text, tables, JSON, or streams; and
- rendering each terminal error once at the command boundary.

`internal/app` is the application boundary. It owns:

- semantic validation and defaults;
- durable resource resolution and canonical request construction;
- identity and timestamp generation;
- operation ordering, compensation, reconciliation, and observation;
- coordination across machine, image, network, pairing, and stack resources;
  and
- typed results sufficient for every CLI renderer without a second lookup.

Resource packages and providers own their narrow domain mutations and external
effects. `internal/clients` remains reserved for direct third-party tool and
transport adapters. Lower layers return errors and never render CLI output.

The dependency direction is:

```text
cmd/vm -> internal/app runtime factory -> resource services -> providers
   `----> internal/cli --------------------^ typed requests and responses
```

`internal/app` must not import `internal/cli`. Stack orchestration and daemon
workers must not call through a CLI object.

## Invocation scope and runtime

The executable constructs one live `app.RuntimeFactory` and injects it into the
CLI. `RuntimeFactory` is a defined named function type:

```go
type RuntimeFactory func(context.Context, Scope) (Runtime, error)
```

`Scope` contains resolved invocation configuration shared across services,
including the state directory, working directory, standard streams, and the
typed event sink. Cancellation, deadlines, and request tracing remain in the
`context.Context` passed to each operation; configuration and dependencies do
not use context values.

An operation context owns only the request and its launch handshake. It does
not become the lifetime owner of an acknowledged QEMU process or network
anchor. Those long-lived resources run as direct detached processes and are
reconciled from their durable process identities by request passes and background
workers. Requests attempt unrelated recovery first, then require selected-resource
recovery to succeed before executing the operation. Canceling
a request therefore stops unfinished command work without making daemon or
transport lifetime an implicit VM lifecycle policy.

Targeted `stack stop` treats its selected machines and their dependencies as fatal
recovery targets. All anchor maintenance follows machine recovery, with attached
networks treated as target dependencies. Anchor cleanup is
skipped when machine recovery fails; selected anchors still receive fatal,
read-only identity validation. Anchors referenced by configured or
saved runtime NICs are retained while those machines exist, even if saved state
says stopped.

Machine inspection and logs skip target recovery so broken intent remains
inspectable. Kill, force restart, machine deletion, and stack teardown also skip
target preflight and use their operation-owned claims and checks. Force commands
can cancel or strengthen pending intent before attempting termination. Kill and
deletion discover missing runtimes under the machine claim: non-force deletion
refuses a live orphan, and force cleanup persists a verified process identity
before termination. Discovery or termination failures preserve storage. Stack
teardown accepts `--force` before retrying its plan and uses these same machine
cleanup paths. Teardown failures remain fatal.

A stateful invocation lazily opens at most one runtime after resolving its
effective state directory. All services in that runtime share the same store
and scoped dependencies. The CLI closes the runtime and handles a close error
at the command boundary. Stateless help and version paths do not open a
runtime. Process-only commands such as host inspection and daemon setup open a
runtime without durable state.

Foreground and daemon execution use the same factory and application
capabilities. The daemon changes transport and process lifetime, not business
behavior.

BMC power requests use a scoped application executor for typed machine
inspection, start, stop, and kill. The executor owns runtime closure, request
logging, deadlines, and runtime-monitor refresh. A force request wakes the guest-exit
observation for its target. The executor returns the original error causes to the broker without rendering them or
converting machine snapshots through CLI JSON. Restart requests retain their
durable intent and asynchronous reconciliation path.

`Runtime` groups typed service capabilities by resource. An unavailable
operation is represented by a nil function. Adapters must turn a missing
required capability into a structured unavailable diagnostic; they must not
panic or silently skip the operation. The runtime is a composition result, not
a general dependency lookup API, and application workflows should depend on
the narrow operations they call.

## Operation contracts

Application operations use named request, response, and function types:

```go
type CreateMachine func(
	context.Context,
	CreateMachineRequest,
) (CreateMachineResponse, error)

type MachineService struct {
	Create CreateMachine
}
```

Requests express caller intent rather than accepting preassembled persistence
objects. Optional values distinguish omission from an explicit zero whenever
defaulting or validation depends on that distinction. Responses return typed
snapshots and operation results; CLI-specific view types remain separate so
presentation compatibility does not constrain application evolution.

Application operations return `error` as their final result. Partial-success
operations may return both a populated response and an error so the CLI can
render successful resource identifiers before the terminal diagnostic.
Providers classify OS, transport, protocol, and third-party failures at their
semantic boundary and preserve their causes.

Interactive and long-lived behavior is represented by typed session, stream,
or callback capabilities rather than forcing all output into buffered values.
Progress and recoverable warnings cross the boundary through typed application
events. The CLI selects their destination and wording; the application layer
decides when the event occurs.

## SDK decision

Version 1 does not expose `internal/app` as a public Go API and does not promise
compatibility for its request, response, service, or domain types. Keeping the
boundary internal allows the contracts to settle without coupling storage
snapshots or CLI JSON schemas to a module API.

Any future SDK proposal must start from the named operation shapes in this
boundary and decide explicitly:

- whether public responses use independent DTOs rather than internal domain
  snapshots;
- which streaming and event contracts are stable;
- how API compatibility and versioning are governed; and
- whether the SDK belongs at the module root or in a separately versioned
  module.

The CLI must not be used as a library substitute, and new application behavior
must not be added to CLI handlers while a public SDK decision is deferred.

## Verification contract

Changes at this boundary must preserve:

- exact command output, structured diagnostics, and exit-status tests;
- direct application tests for semantic validation, defaults, resource
  resolution, mutation ordering, and typed responses;
- runtime-factory tests for scope isolation, lazy opening, closure, missing
  capabilities, and independent state directories;
- real temporary state stores with narrow dry external clients for behavior
  and action traces; and
- the repository `just check-ci` gate, including Go tests, `gosec`, `go vet`,
  and `staticcheck`.

Adding an application capability does not authorize a CLI compatibility,
stack YAML schema, or persistent-state change. Those contracts retain their
own approval and migration requirements.

## Shared machine lifecycle

`internal/lifecycle.MachineService` is the owner of machine transition and
runtime-recovery policy. CLI and stack application services, the scoped BMC
executor, and authorized device requests all use that service. Background
reconciliation schedules work; it calls `Recover` for one canonical machine ID
or `RecoverAll` for a directory instead of manipulating QEMU, networking, or
machine runtime records itself. Network-anchor reconciliation remains owned by
the network recovery path.

Recovery is distinct from replaying a start or restart request. The machine
service selects completion, cleanup, or an uncertain outcome from durable
intent and exact runtime identity. It preserves active operation claims,
foreground force-request priority, and one-shot media boot review semantics.
Unexpected process exits do not imply permission to restart a guest.

Foreground and background composition use the same machine-resource factory.
`MachineDependencies` supplies launch checks and media cleanup at construction;
these policies are shared by every internal transition implementation and are
not patched into individual launch paths after construction.

The BMC broker retains transport authentication, operation admission,
coalescing, and worker scheduling. Its scoped executor delegates restart
reservation, recovery of accepted restart intent, and terminal failure cleanup
to the machine lifecycle service. Device authority is still rechecked under the
machine claim. These boundaries do not change CLI output, stack YAML, persistent
schema, or the lifetime of successfully detached runtimes.
