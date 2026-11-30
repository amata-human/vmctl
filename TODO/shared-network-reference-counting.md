<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Shared stack network ownership and reference counting

Status: proposed

Priority: MEDIUM

Progress: current networks have one lifecycle owner by stack name and external
consumer references are not stored durably. The earlier `stack_deployments`
identity used by network pairing has been retired from the current schema.

## Motivation

A stack-created network stores one owning stack name. Another stack may attach
machines by naming that network directly on a NIC, or by declaring an
`external: true` alias, but `vm` does not record the declarative consumer
relationship. Attached machine records currently
prevent deletion while those machines exist, yet there is no reference count,
consumer listing, ownership transfer, or protection for a consumer stack that
has declared the network but has not created a machine. Independent stacks
sharing one network make this lifecycle ambiguity visible and justify a
general design review.

## Scope

- Define the difference between lifecycle ownership, attachment use, and a
  declarative stack reference.
- Introduce a stable, host-local stack identity and use it for durable
  references to managed networks.
- Decide whether one stack remains the sole owner or ownership itself may be
  shared.
- Define creation, stack-up, stack-down, network-destroy, and failed-operation
  behavior when consumers exist.
- Make network inspection report the owner, consumer stacks, and attached
  machines separately.
- Define atomicity, idempotency, stale-reference reconciliation, and migration
  for existing SQLite state.
- Cover ordinary local networks, exported networks, and cross-host pair
  segments without conflating their runtime lifecycles.
- Produce actionable structured errors with the exact dependent stacks and
  recovery commands.

## Non-goals

- Distributed consensus or a shared SQLite database across hosts.
- Automatically editing, starting, stopping, or deleting another stack.
- Replacing machine attachment checks with reference counts; both invariants
  remain necessary.
- Treating a reference count as authorization to adopt an unmanaged network.
- Automatically transferring ownership during destructive operations without
  an explicit and recoverable contract.
- Adding or changing a stack YAML field; stack identity remains host-local
  state derived from the resolved stack name.
- Changing `vm network pair` token exchange or WireGuard/VXLAN semantics as
  part of the initial investigation.

## Proposed CLI and data model

The leading model keeps one lifecycle owner and adds durable consumer
references. Stack identity is local to one state directory and is represented
by a generated UUID with a unique stack-name lookup key:

```text
stack_instances
  id             TEXT PRIMARY KEY
  name           TEXT NOT NULL UNIQUE
  created_at
  updated_at

stack_network_references
  stack_id       -> stack_instances.id
  network_id     -> networks.id
  role           owner | consumer
  created_at
  updated_at
  PRIMARY KEY (stack_id, network_id)
```

The state database scopes the identity, so the same stack name in another state
directory is unrelated. A moved stack file with the same resolved stack name
reuses the identity; canonical source path is invocation and diagnostic
metadata, not identity. Renaming a stack creates a new identity and never
silently transfers ownership or references.

The existing `networks.stack` value remains authoritative during the initial
compatibility migration. Migration creates one stack instance for each
non-empty saved owner name and backfills its owner reference without changing
network IDs or names. Ownership may move entirely to the normalized owner row
only after forward and rollback invariants are accepted. An owner is
responsible for creating runtime state. A consumer may attach machines but
cannot change MTU, export state, cross-host segment identity, or delete the
network.

Candidate behavior:

- `vm stack up` records all owned and external references, whether direct or
  explicitly aliased, transactionally
  before creating machines, and removes newly added references if convergence
  fails without leaving resources.
- `vm stack down` deletes its machines, then releases its consumer references.
  An owner down is blocked while consumer references or foreign machine
  attachments remain.
- `vm network destroy` is blocked by owner/consumer references as well as
  machine attachments.
- `vm network inspect` reports `owner stack`, `referenced by stacks`, and
  `attached machines` as distinct fields.
- `vm stack ps` or `vm stack config` may expose unresolved external references
  without mutating them.

The default error for owner teardown should resemble:

```text
vm: stack network is still referenced
  network: site-controller
  owner stack: base-lab
  referenced by stacks:
    shared-services
  hint: run 'vm stack down -f examples/shared-services/vm.yaml' first
```

Ownership transfer, if supported, should require a separate explicit command
such as `vm network transfer --to-stack <stack> <network>` and must never be an
implicit effect of `stack down`.

Lost or moved stack files do not trigger reference garbage collection. Stale
references remain inspectable and require an explicit, preflighted release
operation whose exact CLI is decided before implementation.

## Implementation phases

1. Audit current network ownership, external resolution, stack identity,
   machine attachment, export, pair, and teardown transactions.
2. Record the sole-owner-plus-references decision and the stable stack-instance
   identity, rename, and source-move contracts.
3. Prototype the schema and compatibility migration with invariant tests; do
   not mutate live runtime behavior until rollback is reliable.
4. Record references during stack convergence and expose them through network
   inspection.
5. Enforce reference-aware stack and imperative deletion with structured
   diagnostics.
6. Add reconciliation for stale stack instances, missing networks, partially
   failed stack-up/down, and state imported from older versions.
7. Exercise ordinary, exported, and paired networks in live lifecycle tests,
   then document the accepted behavior and verification requirements in
   `docs/yaml-stacks.md`.

## Verification strategy

- Unit-test schema migration, uniqueness, foreign keys, and transaction
  rollback under injected failures.
- Prove migration backfills exactly one stable owner identity and owner
  reference for every distinct non-empty `networks.stack` value while a fresh
  database does not recreate the retired `stack_deployments` table.
- Prove the same stack name loaded from a moved source path reuses its identity,
  while a renamed stack cannot adopt or release the old identity implicitly.
- Test two stacks referencing one network before either consumer creates a VM.
- Test that consumer down releases only its reference and resources.
- Test that owner down and imperative destroy fail while any consumer reference
  or foreign attachment exists and list every blocker deterministically.
- Test idempotent repeated `stack up`, `stack down`, and reconciliation.
- Test crashes between reference creation, machine creation, machine deletion,
  and reference release.
- Test exported-network and cross-host-pair teardown ordering without deleting
  host runtime owned by another lifecycle object.
- Live-accept two independent stacks sharing one network, including independent
  consumer teardown/recreate and an intentionally misordered owner teardown.
- Run race tests around concurrent stack operations targeting the same network.

## Acceptance criteria

- `vm` durably identifies one lifecycle owner and every consumer stack for a
  managed network.
- A network cannot be deleted while a consumer reference or machine attachment
  exists, including the declaration-before-machine interval.
- Consumer teardown never deletes or mutates owner-controlled network runtime.
- Owner teardown reports all consumer stacks and a safe recovery order.
- Repeated and failed operations do not leak references or undercount active
  consumers.
- Existing state migrates without changing network IDs, names, attachments,
  exports, or pair segment bindings.
- Inspection clearly distinguishes declarative references from actual machine
  attachments and runtime observations.
- No implicit ownership transfer occurs.

## Risks

- A naive integer counter can drift because it cannot identify which stack owns
  each reference; normalized reference rows are safer but more complex.
- Treating canonical source path as identity would strand references when a
  stack file moves; treating a renamed stack as the same identity would permit
  implicit adoption.
- A failed owner teardown may partially remove machines before discovering a
  consumer unless dependency checks happen before mutation.
- Reference rows can outlive deleted or moved stack files, requiring an
  explicit reconciliation policy.
- Export and cross-host pair state add independent blockers that must not be
  hidden behind a single generic count.
- Concurrent stack processes may race unless reference changes and resource
  checks share appropriate SQLite transactions.

## Unresolved decisions

- Whether `networks.stack` remains authoritative or ownership moves entirely
  into the reference relation.
- Whether stack rename is permanently modeled as a new identity or gains a
  separate explicit transfer operation later.
- Whether `stack validate` remains state-free while `stack config` may report
  unresolved external networks.
- Whether stopped consumer machines and declaration-only consumers have the
  same teardown weight.
- Whether an explicit ownership-transfer command is useful or unnecessary.
- The exact inspection and explicit release CLI for a stale reference when its
  stack file is lost.
- How reference semantics would interact with any future explicitly approved
  cross-host storage model.
