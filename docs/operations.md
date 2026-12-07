<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Resource operations and recovery

VM exposes direct resource-service methods for state-changing work. Command
adapters resolve user syntax into typed requests and call methods such as
`MachineService.Create`, `StackService.Up`, `NetworkService.Destroy`,
`ExportService.Export`, `PairingService.Offer`, and `ImageService.Build`.

## Operation contract

Each service owns the complete behavior of its resource:

1. Resolve canonical identities and validate all knowable prerequisites before
   the first durable or external effect.
2. Retain any snapshot needed to detect a concurrent change, as a private
   implementation value.
3. Recheck race-sensitive state at the narrowest transactional boundary.
4. Perform external effects outside SQLite transactions.
5. Compensate bounded failures when doing so is safe. If compensation is
   incomplete, retain the primary failure and attach cleanup failures as
   related causes.
6. Preserve intentional partial progress when rollback would be unsafe, and
   provide an inspect, retry, or reconcile path.
7. Observe runtime independently from saved intent. A failed observation after
   a successful mutation does not undo that mutation.

Domain values are passive saved or observed data. The named service is the
application boundary; callers do not execute a second lifecycle protocol.

SQLite transactions remain focused and never include QEMU, QMP, filesystem,
network, SSH, Packer, or other third-party I/O. Stateful external operations
must be idempotent, safely compensable, or diagnosably incomplete so retry can
converge.

Machine lifecycle operations hold one owner-only, per-machine claim across
physical effects and the corresponding catalog updates. Commands and BMC
handlers share an in-process claim. An owner-only state-directory `flock` also preserves exclusion with explicitly privileged
commands running in a separate process. Process exit releases the kernel claim;
the empty lock file remains so the same machine ID always selects the same
inode. Claims for different machines are independent, and composite operations
such as restart and network link changes retain one claim across all of their phases.

`vm kill` and BMC `ForceOff` record stopped as the desired state and cancel
the pending boot before waiting for the machine claim. BMC `ForceRestart`
reserves a forced reboot. In the daemon, each accepted override wakes the
target's graceful shutdown observation and schedules exact reconciliation.
An in-flight QMP command keeps its normal deadline. The shutdown owner checks
the current generation after the command returns and force-stops a guest that
is still alive. Other machines continue independently. A successful
`vm kill` means the machine is stopped. A BMC response acknowledges acceptance,
and the power-operation query reports completion.

Runtime reconciliation shares this claim, re-resolves the machine after entry,
and holds it across observation, cleanup, and the saved-state update so it
cannot mix observations from one runtime generation with another generation's
catalog record.

## Machine operations

| Operation | Ordering and checks | Failure behavior |
| --- | --- | --- |
| create | Validate the complete registration and catalog conflicts; optionally clone the image disk and create a config drive; transactionally add a stopped machine. | Storage is removed after disk, config-drive, or registration failure. Cleanup failures remain related causes. |
| run | Create the machine, durably accept an immutable boot reservation, prepare networking, save a runtime generation, and launch QEMU. Commit observed execution and selection consumption atomically; readiness runs afterward. | Failures before boot acceptance clean registration and storage when safe. Once accepted, intent and storage survive attempt failure or caller disconnection; recovery adopts execution, resumes launch setup, or retries a proven absent runtime. Explicit stop or deletion cancels accepted intent. Readiness failure leaves the machine running. |
| clone | Resolve a stopped source and new identity; recheck the complete source definition before I/O and inside registration; copy disk/config drive; register the stopped clone. | A source change before I/O has no effect. A change during storage preparation prevents registration and cleans partial storage. |
| start | Validate the stopped machine and pinned image; durably accept an immutable boot reservation; prepare networking and save a runtime generation before launch; commit observed execution and selection consumption atomically. | Request disconnection and attempt failure retain accepted intent. Recovery adopts executing CPUs, resumes paused launch setup, or retries a proven absent runtime. Completion commit failure preserves the same generation. |
| restart | Save boot intent, original generation, shutdown policy, accelerator, and source reservation before runtime effects; stop the original; use the shared accepted-launch path. | Caller deadlines and daemon exits retain intent. A newer source selection affects only a future boot. Explicit stop/deletion cancels intent; stale workers cannot complete it. Once execution completes, a subsequent guest shutdown does not replay the operation. |
| stop / kill | Require running or frozen state; optionally resume; stop or kill QEMU; release networking; transactionally save stopped state and clear observations. Kill also supersedes an incomplete restart, including one whose original runtime already stopped. | Runtime mutation is not reversed. Disconnect ends a graceful wait and relinquishes its cleanup policy; an already delivered powerdown may still complete. Network or state failure reports the possible runtime/saved-state disagreement. |
| pause / unpause | Recheck the required state, perform QMP control, then transactionally save the result state. | A concurrent state change fails before QMP. A state-write failure after QMP directs runtime inspection. |
| publish / unpublish | Snapshot machine lifecycle and publications; recheck it; mutate live forwarding when needed; update the saved publication list. | Publish rolls back runtime after a failed save. Unpublish reports disagreement when its save fails after runtime removal. Stopped-machine clearing changes saved state only. |
| network attach | Validate ownership, state, capacity, topology, and duplicate intent; prepare one TAP; save desired plus `prepared` runtime state; add the QEMU netdev/device; save `attached`. Stopped machines update intent only. | Pre-save failure releases the prepared TAP. QMP or final-save uncertainty retains inspectable `prepared` state. `vm network reconcile --machine` verifies boot, QEMU device/netdev, and owned TAP effects before completing, cleaning, or requiring stop/start. |
| network detach | Validate ownership and presence. Save the desired link state. On a running machine, record a pending change, set the NIC link down through QMP, and acknowledge it. Attaching the same network reconnects the NIC. | The NIC keeps its slot, MAC, and TAP. After interruption the operation can reapply its saved link state. A cold start applies it before guest execution. |
| stack NIC reconcile | Preflight every existing stack machine. Live-attach appended NICs when supported; otherwise stop or kill once, replace the complete stopped intent, and start. | Confirmation failure causes no effects. Earlier machines remain converged if a later change fails; stopped saved intent makes retry idempotent. |
| rm | Snapshot identity, ownership, lifecycle, publications, and storage; validate explicit force/ownership policy; optionally clear publications and kill runtime; remove the row; remove storage. | Concurrent change fails before effects. Later failures can leave safe partial progress. Storage failure diagnoses an orphan after row removal. |

Resolved guest environment values are used only by creation and config-drive
preparation. They are not stored in diagnostics, action traces, provenance, or
private operation snapshots.

## Stack operations

`StackService.Up`, `Stop`, and `Down` validate the complete affected set before
their first effect and then perform their resource operations directly. They do
not build or execute a separate workflow plan.

- `Up` validates ownership and desired-machine drift, rechecks every expected
  present or absent resource, records the manifest path, digest, and machine
  dependency order, creates networks, creates or starts machines in dependency
  order, waits when requested, and finally inspects export drift.
- `Stop` validates every selected machine before stopping machines in reverse
  dependency order.
- `Down` selects the declared owned machines and networks, reports same-stack
  resources omitted from the file as retained orphans, validates pair and
  attachment dependencies, stops or kills machines in reverse dependency
  order, destroys machines, and deletes networks in deterministic reverse-name
  order. `--remove-orphans` expands the selected set to every resource carrying
  the stack ownership marker. Name-based teardown always selects that complete
  ownership set and uses the saved dependency order without reopening the
  manifest. Successful complete teardown removes the stack registration;
  partial or failed teardown retains it for discovery and retry.

Stack work is intentionally not one transaction. Completed earlier effects
remain visible when a later effect fails, and retry resumes from current saved
state.

## Network and export operations

- Network creation validates name and MTU and transactionally registers the
  canonical identity. Runtime is created lazily by consumers.
- Network destruction rejects unauthorized stack ownership, snapshots the
  record, transactionally rechecks and removes it, and then deletes runtime.
  Runtime failure restores the row when possible; restoration failure retains
  both causes and reports disagreement.
- Export creates or reuses a stable export identity, records an applying
  marker, publishes the host link idempotently, saves visible/ready intent,
  and observes runtime. Runtime failure removes a new row or restores the
  previous ready row.
- Unexport records applying intent, removes the owned host link, releases an
  unused namespace, and saves hidden/ready state. Runtime failure restores the
  previous ready state.
- Managed-link create first saves present/applying intent, creates its owned
  export, validates the external interface, converges the aliased bridge and
  two memberships, and then saves ready state. A repeated identical create
  reconciles the same identities. Failed initial setup compensates the bridge,
  export, and intent only when each earlier cleanup succeeds; incomplete
  cleanup retains intent so retry can still prove ownership.
- Managed-link removal first saves absent/applying intent, detaches the
  external interface without deleting it or changing its L3/MTU state, deletes
  the owned bridge, withdraws and forgets the link-owned export, and finally
  removes the saved link. Reconcile finishes either saved present or absent
  intent.

Network observation joins saved networks and exports with fresh bounded
runtime inspection. Reconciliation never overwrites declared configuration
from a stale observation.

## Pairing operations

- Offer and accept validate exchange material, endpoint availability, MTU,
  VNI, addresses, transport settings, and existing identity before generating
  a private key. Key creation and pair registration are ordered so failed
  registration removes the key.
- Complete rechecks the pending exchange, saves peer identity and configured
  intent, and leaves runtime convergence retryable.
- Reconcile validates configured v2 state, rechecks the saved pair, converges
  namespace/WireGuard/VXLAN runtime, reloads saved state, and then observes it.
- Cancel and removal recheck the saved pair. Pending removal deletes key and
  row without runtime teardown. Configured removal deletes runtime, then key,
  then row; runtime failure leaves key and row intact for retry. Before any
  teardown, removal requires the saved private-key path to equal
  `<state>/pairs/<pair-id>/private.key`. It opens the state and pair
  directories without following symlinks and removes the key relative to
  retained directory descriptors. A mismatched saved path is rejected before
  runtime teardown. An unsafe filesystem component is never followed, and an
  outside file and the pair row remain unchanged.

Saved exchange and apply markers are not runtime truth. List, inspect, hint,
and reconcile use fresh bounded observation.

## Image operations

- Build validates catalog safety, prepares the managed SSH identity, invokes
  the builder, publishes an immutable content-addressed artifact, repeats the
  dependency guard inside the catalog transaction, and cleans a newly created
  artifact if publication fails.
- Import validates its envelope and artifact, copies into temporary managed
  storage, atomically publishes the file and catalog record, and removes
  partial storage on failure.
- Delete resolves selected versions and dependencies, optionally destroys
  dependent machines, transactionally rechecks the catalog and dependency
  set, removes records, repairs current tags, and deletes only unreferenced
  managed artifacts.
- Prune transactionally rechecks the exact unused non-current set before
  deleting records and artifacts.

Missing artifacts do not block catalog cleanup. Artifact-removal failure after
catalog deletion reports the orphaned path. Multi-target and forced operations
may retain successful partial progress and are safe to reconstruct from the
remaining state on retry.

## Errors and observation

Product-facing failures use structured diagnostics with a short summary,
precise labeled context, and an actionable hint when one exists. Lower layers
return errors; the command boundary renders each error once. Third-party and OS
failures are classified at their nearest semantic boundary while preserving
wrapped causes for `errors.Is` and `errors.As`.

Readiness, health, export inspection, pair observation, and other post-mutation
observations do not roll back a completed state change. Their diagnostics must
identify the saved outcome and the next inspect or reconcile action.
