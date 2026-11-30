<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Deferred stack format 1.0 work

These ticket drafts are ready to copy into Jira or GitHub. They have not been
created in either service. The current implementation provides loading,
validation, normalization, diagnostics, and the internal attachment identity
foundation. Runtime commands remain gated until their execution contract is
implemented. Existing stacks retain their legacy format.

## Ticket 1

**Title:** Implement stack-scoped resources and named/inline device ownership for format 1.0

**Body:**

The format 1.0 frontend accepts stack-local resources and inline device
definitions. Implement resource resolution and lifecycle ownership so these
declarations can be applied without adopting unrelated resources or deleting
shared instances.

Acceptance criteria:

- Owned network names are scoped to their stack. External aliases resolve exact
  host names and never create or delete the external resource.
- Two stacks can use identical local network and device keys independently.
- Root and inline devices use the same instance model and capability checks,
  with persisted ownership identifying stack, machine, and attachment as needed.
- Stopping or compatibly recreating a machine preserves its inline device state.
  Removing its logical owner cleans it up. Removing one consumer preserves a
  shared root device; deletion with remaining consumers is rejected.
- Normalized metadata survives persistence and inspection. Metadata-only changes
  do not restart hardware, change identity, or rebuild packages.
- Cleanup is retryable after interruption. Tests cover ownership collisions,
  shared consumers, restart/recreation, and interrupted cleanup.
- Legacy registrations are not automatically converted or adopted.

Dependencies: the format 1.0 frontend and stable attachment identity foundation.
This ticket does not by itself remove the runtime command gates.

## Ticket 2

**Title:** Add read-only planning and enable supported format 1.0 runtime operations

**Body:**

Format 1.0 currently supports validation and normalized configuration output.
Implement a read-only change plan and the corresponding execution paths before
enabling build, image transfer, deployment, inspection, stop, and teardown.

Acceptance criteria:

- Planning resolves references, defaults, ownership, package capabilities, and
  effective changes without creating resources, writing state, building images,
  or downloading assets. Missing information is reported explicitly.
- Plans show create, update, restart, replacement, and removal effects. Recheck
  the expected state before apply to reject stale plans.
- Omitted NICs retain the host default-network behavior; explicit empty maps
  suppress ordinary NICs. Materialization preserves the implicit NIC's identity
  and never reserves a user-provided attachment name.
- Named NICs, disks, and device bindings use persisted identity and allocation.
  Update network lifecycle attachment and detach paths to use attachment identity;
  multiple named NICs may share a network without being rejected or conflated.
  Connect named disk identities to the persisted hardware planner, retaining
  assignments alongside root disks, config drives, NICs, native devices, egress,
  and vsock devices. Verify guest-visible addresses across updates.
- `service_started` permits a dependent to start after its prerequisite starts,
  independently of that prerequisite's optional readiness wait.
- Environment imports resolve from the invoking client's environment before
  builds or stack mutation. Missing variables fail; empty values are accepted.
  Validate resolved value limits without printing their contents. Validation
  and configuration output continue preserving the original references.
- Image build/pull/push policies recognize format capabilities rather than
  checking only for exactly version 0.7. Image-only deployment does not require
  local build directories.
- Integrate format 1.0 declarations with snapshot capture and restore, including
  machine names, power-control relationships, and persisted attachment identity.
- Unavailable backend capabilities fail with the declaration, field path, and
  required capability before changing runtime resources. No accepted setting is
  silently ignored.
- Remove command gates only for operations whose complete contract is supported.
- Linux acceptance tests cover a new stack, repeated apply, daemon restart,
  attachment reorder/add/remove, unchanged MACs and disk identities, explicit and
  automatic PCI placement, readiness scheduling, and resumable teardown.
  Real VM tests use the repository's disposable development-VM workflow.

Dependencies: Ticket 1 and the attachment identity foundation. Initial execution
uses supported existing backends; Tickets 3 and 4 are not release prerequisites.
In-place upgrades of legacy stacks remain excluded.

## Ticket 3

**Title:** Add standalone virtual-switch device backends

**Body:**

The schema describes standalone device ports connected to declared networks.
Implement the backend capability for virtual switches independently of
VM-attached PCI endpoints.

Acceptance criteria:

- Device packages advertise independent Ethernet ports and forwarding
  capabilities. Unknown ports and incompatible endpoint types are rejected.
- Port-to-network wiring is created, inspected, updated, and removed with the
  owning device's lifecycle, without requiring a fabricated VM PCI attachment.
- Port claims and shared consumers are validated before effects.
- Tests verify forwarding, isolation, reconnect/restart behavior, and cleanup
  after partial failure.
- Unsupported packages continue producing explicit capability errors.
- Management of external physical switches is outside this ticket.

Dependencies: Tickets 1 and 2. No stack YAML additions are required by this
ticket; any newly discovered schema changes need separate approval.

## Ticket 4

**Title:** Add hardware-backed virtual GPU allocation and lifecycle support

**Body:**

Implement a device backend that distinguishes a VM-owned vGPU instance from the
physical GPU providing its resources.

Acceptance criteria:

- Discover and validate supported profiles, host prerequisites, and available
  capacity. Unsupported combinations fail before allocation.
- Persist allocations and prevent concurrent consumers from exceeding capacity
  or claiming incompatible resources.
- Bind instances using the existing named/inline ownership and stable attachment
  identity contracts.
- Preserve supported allocations across restart; release resources on owner
  removal and recover from interrupted allocation or cleanup.
- Provide hardware integration tests for allocation, contention, restart, and
  release. Unsupported hosts report a capability error.

Dependencies: Tickets 1 and 2 and an available backend/test host. This capability
is not required for the initial format 1.0 execution release.

## Ticket 5

**Title:** Design explicit migration of existing stacks to format 1.0

**Body:**

Existing stacks remain on their recorded 0.x format. Design an explicit migration
workflow after new-stack execution is established; changing the version string
must never silently adopt or recreate existing resources.

Acceptance criteria:

- Preview the declaration changes and map existing resource/attachment identities
  to new names before applying a conversion.
- Preserve existing UUIDs, MACs, disk identities, slots, and device state when
  mappings are unambiguous and explicitly approved.
- Convert implicit default/external network connections into a representation
  that preserves their effective behavior.
- Retain environment source references using `value_from.env`; never resolve
  them into literal configuration during migration.
- Identify settings without a format 1.0 equivalent, including nondefault MTUs.
  Decide whether to block or produce an incomplete draft before implementation;
  neither behavior is specified by the current release scope.
- Define interruption recovery and compatibility with existing registrations.
  Test migrated stacks across state reload and subsequent reconciliation.

Dependencies: Tickets 1 and 2. The command/API and migration behavior require a
separate design decision; this ticket is explicitly deferred beyond the initial
format 1.0 release.
