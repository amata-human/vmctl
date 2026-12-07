<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# User runtime daemon

Stateful `vm` commands run through one per-user runtime daemon. The daemon is
the same executable as the CLI and runs in the foreground as `vm daemon`.
`vm setup` installs and starts its user-owned systemd service:

```sh
vm setup
systemctl --user status vm-daemon.service
```

Run `vm setup` without `sudo`. It writes
`$XDG_CONFIG_HOME/systemd/user/vm-daemon.service` (or the platform user-config
equivalent), reloads the user service manager, and enables and starts the unit.
The unit records the absolute path of the executable used for setup. Rerun
`vm setup` after moving a checkout-local binary or switching to a different
installation.

Host dependency and security-policy installation remains a separate
administrator operation under `vm host setup`. User daemon setup never installs
packages, writes system policy, or elevates itself.

Unregister the user service with:

```sh
vm setup --uninstall
```

Uninstall validates that `vm-daemon.service` is a regular VM-managed unit,
disables and stops it, removes that exact unit file, and reloads the user
service manager. It is idempotent when the unit is absent and refuses to
remove a conflicting or customized unit at the expected path. Run it without
`sudo`.

This operation unregisters the daemon; it is not VM teardown. It does not
delete state databases, images, disks, runtime directories, or network intent,
and it does not request that direct VM or network runtime processes stop.
Stopping the daemon can cancel a command currently in flight. Run `vm setup`
again before ordinary lifecycle operations; the daemon reconciles saved state
with surviving runtimes in the background.

## Command boundary

![Ordinary stateful Vmctl commands pass through a same-user Unix socket to one daemon, which shares state stores and coordinates detached runtime processes. Successfully launched runtimes survive client exit and daemon restart.](diagrams/runtime-daemon.svg)

Machine, image, network, and stack commands are sent to
`$XDG_RUNTIME_DIR/vm/daemon.sock`. Administrative commands (`setup`, `daemon`,
`host`, and `doctor`), help, version, completion, and hidden helper processes
stay in the invoking process so recovery remains available when the daemon is
down. An explicitly root-run stateful command also stays local: the
unprivileged user daemon cannot inherit or proxy root capabilities. This keeps
the existing `sudo vm network export`, unexport, managed-link mutation, and
privileged network-pair repair boundary; ordinary lifecycle commands must run
without `sudo`.

`vm state list`, `vm state default <id|path|name>`, and `vm state rm <id>` use
bounded control requests on the same owner-only socket without starting a
command goroutine. List and default do not open a state database. Removal opens
only the selected database to enforce its machine-runtime precondition before
deleting it and updating the registry owned by the running daemon itself.

Each request carries its original arguments, absolute working directory, and
process environment. Standard input, output, and error are passed as file
descriptors rather than buffered through a text protocol. Interactive shells,
confirmations, binary image streams, exit status, project configuration, and
relative paths therefore retain the foreground CLI's behavior. Request values
are neither written to daemon logs nor persisted by the transport.

The daemon dispatches each accepted command in a goroutine in its own process.
Commands can therefore overlap while they perform builds, wait for readiness,
follow logs, or run interactive sessions. Request-scoped context carries the
caller's working directory, environment, streams, deadline, and logger without
mutating daemon process globals. The daemon retains one SQLite Store per state
directory until removal or shutdown, so every command goroutine uses the same
connection pool and database identity. Requests using different state
directories remain independent.

Durable state uses SQLite's rollback journal with `synchronous=FULL`. This
avoids a cross-process shared-memory mapping: abruptly killing a direct/root
peer cannot truncate a WAL shared-memory file still mapped by the daemon. The
state lock continues to serialize database transactions across the daemon and
the explicit privileged-process exception.

Machine mutations add a narrower in-memory claim keyed by canonical machine
UUID. It spans the selected machine's external effects and catalog update,
preventing overlapping command goroutines from controlling the same QEMU
runtime while allowing operations on different machines to proceed. Direct
privileged commands remain a separate-process exception, so the same claim
also retains an owner-only compatibility flock. Runtime reconciliation uses
the claim, resolves saved runtime after acquiring it, and retains it through
process observation, cleanup, and the catalog update.

Managed subprocesses started by a request lead their own process groups and
are bounded by the request context. Orderly daemon shutdown cancels active
requests, terminates their subprocess groups, waits for their goroutines, and
then closes retained state stores. There is no command-worker process or worker
ledger to recover after abrupt daemon death. Successfully detached QEMU, passt, and
network-anchor processes remain independent runtime resources and are handled
through durable runtime reconciliation.

Closing the client connection cancels its foreground command, including state
registration, waits for state access, and request-owned subprocess groups.
Received output pipes use independent, cancellable handles so a wrapper holding
an unread pipe open cannot keep the command blocked after disconnect. Successfully
started VMs remain running; a canceled stack stops advancing to further VMs and
uses bounded cleanup for incomplete work. A wrapper must terminate its `vm`
child or close the command connection to trigger this cancellation.

Once a boot intent has been durably accepted, disconnecting its caller ends
only the foreground wait. Starts and restarts continue through background
reconciliation until execution completes or explicit stop, deletion, or a
superseding operation cancels them. During graceful shutdown, `vm kill` or a BMC force request wakes the
exit observation. The machine owner checks the process generation and handles
the forced stop under its existing claim. See [operation ordering](operations.md#machine-operations).

QEMU and passt use the shared `internal/launch.Launch(ctx, Spec)` boundary.
Each tool daemonizes itself; Vmctl does not create a per-VM systemd service.
Passt writes `passt.log` in the private VM runtime directory. Its durable
process record includes PID, process start time, and host boot ID. Stop uses
an identity-verified pidfd, so PID reuse cannot redirect a signal to another
process. The daemon's reconciliation sweep (normally every 30 seconds) restores
missing passt processes for verified running VMs using their saved port mappings.
Transport restarts interrupt existing connections; QEMU reconnects to the socket.
Recovery resumes after a daemon restart, while healthy transports remain running.

Before upgrading from per-VM passt systemd services, stop the affected VMs with
the version that launched them. A live PID file without a durable identity is
rejected rather than adopted or signaled. The same safeguard applies if a launch
is interrupted before its process identity can be saved.

QEMU processes and network namespace anchors are detached direct processes;
they do not run in per-resource systemd units. SQLite records each runtime's
PID, procfs start time, and host boot ID. Runtime observation and teardown
require that complete identity to match, preventing an old record from
controlling a recycled PID. An unexpected QEMU or anchor exit is observed and
reconciled. A completed boot is never automatically restarted; an unfinished
accepted boot continues toward execution. Restarting or uninstalling the
daemon does not stop a successfully launched runtime. Explicit VM or network
teardown signals only the exact observed owned process.

Before runtime effects, lifecycle saves accepted intent and an immutable boot
source reservation. Before launching QEMU it also saves the runtime generation
and owner-controlled PID-file, QMP, log, and network locators. Recovery observes
that exact process: it commits an executing runtime, finishes setup and resumes
a paused runtime, or retries a proven absent runtime. Lost acknowledgements and
failed completion commits retain the generation. Observation errors retain
intent and retry with bounded backoff. The completion transaction records the
running runtime, consumes the matching one-time selection, removes intent, and
completes an associated active power request. Guest readiness is separate.

When the daemon starts, it reads its owner-only state-directory registry and
reconciles the machines and network anchors in every registered SQLite store.
It clears identities for processes proven absent, cleans incomplete launches,
backfills a complete identity for a live legacy record, and reports an identity
conflict without adopting or signaling a different live process. A corrupt or
unavailable state directory is reported as a recoverable warning and does not
block unrelated directories. Startup reconciliation inventories saved
resources and owner-controlled runtime generations for registered machines.

Daemon-served lifecycle requests recover their selected targets before executing
the operation, without constructing an unrelated-resource inventory. A failure
recovering a selected target stops the requested operation. Machine list and
inspection requests, including `vm ps`, read saved state without synchronous
recovery. A recently exited guest may therefore still be listed as running.
Fresh disk observations requested by disk columns or JSON output do not perform
lifecycle recovery or validate process liveness.

Daemon commands queue asynchronous process-watch refreshes before execution and
after completion. A refresh checks saved process identities and requests machine
recovery when it detects a missed exit, even if pidfd registration previously
failed. A later `vm ps` can show the result before the periodic sweep runs; the
current command does not wait for the refresh or recovery to finish. Repeating
reads does not guarantee that the next response is current.

Targeted `stack stop` recovers the selected machines and their owned media.
Focused preflight validates network anchor identity for explicitly selected
networks and links; selecting a machine does not automatically select its NIC
networks for that validation. It does not reclaim network namespaces, since
unrelated consumers may still be uncertain. Background recovery performs global
machine discovery before anchor cleanup. Anchors referenced by configured or
saved runtime NICs are retained while those machines exist, even if saved state
says stopped. Each recovery attempt uses the configured reconciliation timeout;
requests do not run an indefinite retry loop.

In-process callers outside daemon mode retain the broader synchronous recovery
pass. It first attempts unrelated resources, continuing after failures, then
recovers selected targets. Unrelated failures are logged at debug level;
selected-target failures stop the operation. Diagnostic and repair operations
retain their recovery exceptions.

Machine inspection and logs skip target recovery so broken intent remains
inspectable. Kill, force restart, machine deletion, and stack teardown also skip
target preflight and use their operation-owned claims and checks. Force commands
can cancel or strengthen pending intent before attempting termination. Kill and
deletion discover missing runtimes under the machine claim: non-force deletion
refuses a live orphan, and force cleanup persists a verified process identity
before termination. Discovery or termination failures preserve storage. Stack
teardown accepts `--force` before retrying its plan and uses these same machine
cleanup paths. Teardown failures remain fatal.

Target recovery errors and operation errors are returned to the caller.
Cancellation interrupts recovery. Recovery and requested mutations retain their
resource claims and state validation, and never clear uncertain process
identities merely to complete a pass.

Daemon maintenance also runs independently: startup queues registered state
directories, process exits queue exact-machine recovery, and the runtime monitor
schedules full sweeps using each directory's `reconciliation.interval` (default
`30s`). Command completion refreshes process watches without unconditionally
queuing another full sweep. Background failures are reported in daemon logs and
do not become command errors. See
[Daemon reconciliation interval](project-config.md#daemon-reconciliation-interval).

If a stopped machine has no saved runtime but its owner-controlled runtime
directory contains exactly one matching live QEMU process with a complete
process identity and runtime locator, reconciliation atomically adopts it as
the running runtime. This preserves a replacement QEMU that survived a request
failure before its final database commit. An incomplete identity or multiple
discovered runtimes remains a conflict that requires inspection rather than an
arbitrary process selection. Reconciliation never uses forced shutdown to
resolve this case.

The direct processes still belong to the user's systemd slice. Stopping the
user manager or user slice therefore stops them, and a host reboot also ends
them even when lingering is enabled. They are deliberately not recreated at
boot. The next daemon start reconciles saved intent against the absent process
instead of silently starting a VM. To keep the daemon, direct runtimes, and BMC
control available across an ordinary logout, and to start the daemon
automatically at boot, the host administrator must explicitly enable lingering
for the VM owner:

```sh
sudo loginctl enable-linger <username>
loginctl show-user <username> -p Linger
sudo loginctl disable-linger <username>
```

The last command is the explicit rollback. `vm setup` reports the current
`Linger` value and these commands when it is disabled, but never changes login
policy. `vm setup --uninstall` likewise leaves lingering and active runtime
processes unchanged.

The generated user unit declares `StateDirectory=vm` with mode `0700`.
Systemd therefore recreates the daemon's persistent `$XDG_STATE_HOME/vm`
directory before it opens configured output streams or starts the daemon. This
keeps an out-of-band removal from preventing service startup.

One daemon serves all of the user's state directories. The foreground CLI
resolves `--state-dir`, nearest `.vm.cfg`, `VM_STATE_DIR`, a saved registry
default, or the default user state directory to an absolute path and sends it
with the request. Before the request goroutine starts, the daemon records that
path in an owner-only registry and retains its shared Store. `vm state list`
prints each registration's stable path-derived ID, directory basename, default
marker, and absolute path. The
basename is a convenience selector; when two paths have the same basename,
the default command requires an ID prefix or complete path. `vm state default`
changes only fallback selection and never overrides an explicit option,
project configuration, or `VM_STATE_DIR`.

`vm state rm <id>` accepts only a unique full ID or ID prefix. It waits for
in-flight CLI and BMC operations, obtains the selected state store's lock, and
refuses removal when any machine is running, frozen, or retains prepared,
launching, cleaning, or orphaned runtime state. Saved network or pair namespace
runtime also blocks removal so a live host process is not orphaned. The command
also refuses filesystem root and its immediate children, an ancestor of the
user's home, the platform-default VM state directory, the daemon's persistent
global state directory, symlinked or non-directory targets, and existing
directories without a regular `state.db`. Once validation succeeds,
the daemon recursively deletes the directory and only then removes its registry
entry; removing the selected default also clears that selection. A registered
path that is already absent can be unregistered unless it names one of the
reserved canonical directories.

The BMC broker reloads this registry after daemon or host restart, so a guest
CID can be resolved without a foreground controller process.

## Local security boundary

The runtime directory must be absolute, owned by the effective user, and
inaccessible to group and other users. The daemon creates its subdirectory as
`0700`, holds an exclusive owner-only lock, and exposes the socket as `0600`.
It also verifies the peer UID with `SO_PEERCRED`. Only the same local user can
submit requests; the socket is not a cross-user privilege boundary and does
not grant root capabilities.

Guest-originated BMC control uses a separate host AF_VSOCK listener on port
`4051`. It accepts the reusable BMC shim's bounded power-state, power-action,
boot-device read, and boot-device write requests. The kernel-reported peer CID
must identify one running BMC with a durable UUID-to-UUID `power_target`
binding. The request contains no target; the broker derives it from that
binding and invokes only the allowlisted operation. A guest is never given the
Unix socket, a state path, an arbitrary target selector, QMP, or a general
daemon command channel.

The power and virtual-media listeners share a limit of 64 active connections
and four connections per guest CID. Excess connections are closed immediately.
Guests have five seconds to send a request header; configured shorter request
timeouts still apply. After parsing the header, the operation or upload timeout
applies. Listener failure cancels active handlers before shutdown completes.

The BMC listener is independent of the foreground CLI request lane. Its power
and boot-device goroutines enter the same per-machine claim as an ordinary CLI
request, so conflicting operations are serialized across both lanes rather
than only inside the BMC broker. Supported reset actions are `On`, `ForceOn`,
`ForceOff`, `GracefulShutdown`, `GracefulRestart`, `ForceRestart`, `PowerCycle`,
and `ACPowerCycle`. Every action is recorded as a power operation and returns
once that operation is accepted; a background worker then carries it out. On,
shutdown, and force-off requests return the target's power state as observed
when the request was accepted, not the state after the operation completes, so
callers read the outcome from later power-state queries. Restart and
power-cycle requests are accepted only after their restart intent is durably
committed; they do not wait for QEMU shutdown or replacement launch.

Power inspection and synchronous actions call the typed machine application
services directly. They share the daemon's state stores,
request deadlines, and runtime monitoring. Their error causes remain available
to the broker, while guest responses retain the existing bounded diagnostic
summaries.

The bounded virsh shim also implements the `dumpxml [--inactive]` and `define`
sequence used by `bmc-mock` for Redfish `Pxe` and `UefiHttp` boot overrides. A
network-first definition durably arms one network boot for the bound target; a
disk-first definition disarms it. The pending override is retained when launch
fails and consumed only after a successful launch. When a restart is accepted,
its current override is snapshotted in the durable boot intent. A later definition
changes the following boot without changing the accepted restart. It is
independent of the image's declarative `boot-once-network` setting and is not
stack desired state. General libvirt definitions, persistent boot changes through
this legacy protocol, virtual media, and arbitrary boot devices remain outside
this protocol. The separate stack `boot_order` field supplies the default when
no override applies; the legacy disk definition clears the override.

Starts and restarts share durable boot recovery. Restarts first shut down the
original runtime; their replacement follows the same launch path as a start.
`machine_boot_settings` stores future selections, `machine_boot_intents` stores
accepted reservations, and `machine_runtimes` stores attempt identity and phase.
The runtime monitor queues accepted work even before a process exists, and daemon
startup resumes it after a crash. Request deadlines do not delete boot intent.
See [boot-source protocol and migration](bmc-media-boot-once.md).

### Declarative boot defaults

A stack machine's optional `boot_order` supplies persistent device priority
when no BMC selection applies. A BMC's one-time or persistent selection wins.
The accepted boot intent snapshots the machine default independently of the
BMC setting. Completion consumes only a matching one-time BMC selection, never
the declarative default. For one-time boots, QEMU's initial firmware snapshot
uses the selection, and boot indexes are restored before execution so subsequent
guest resets use the default. Omitted defaults preserve existing boot behavior.
Changing the stack default saves it for the next VM launch without restarting or
recreating the guest. Current runtime boot indexes and accepted boot snapshots
remain unchanged.

## Recovery

When a stateful command reports that the daemon is unavailable, rerun setup or
inspect the user unit:

```sh
vm setup
systemctl --user status vm-daemon.service
journalctl --user-unit vm-daemon.service
```

The foreground form is useful for service-manager integration and diagnosis:

```sh
vm daemon
```

AF_VSOCK host ports are shared by all processes on one kernel, including
processes in containers. An isolated container runner can serve its own Unix
command socket while an existing host daemon retains the guest BMC ports:

```sh
vm daemon --command-only
```

This mode omits the power listener on port `4051` and the virtual-media listener
on port `4052`. The Unix command socket,
same-UID peer check, goroutine boundary, and state registry remain active. It is
not used by `vm setup`; the installed user service always starts the full
daemon so BMC power control and virtual media remain available.

Only one daemon can hold a user's runtime lock. A second foreground instance
fails without replacing the active socket.

### Waiting for a machine

`vm wait node --observed stopped --timeout 30s` attaches to the daemon and
returns immediately if the last committed observation matches, the desired
revision is acknowledged, and no boot or forced stop is pending. Otherwise it
waits for a matching observation that meets the same conditions and prints
that snapshot. If a boot completes while a newer desired revision is pending,
an attached observer continues waiting. A waiter for the completed power
operation ID can return at that commit. For example,
a running observation from before an accepted reboot cannot satisfy a new
wait immediately. The observed state can be `running`, `stopped`, or
`frozen`. Use `--observed ready` to require a running snapshot with a
healthy readiness observation from the same boot. Start the guest with its
readiness probe enabled (for example, a stack with `wait_ready: true`).
A successful readiness-probe write wakes matching waiters on a settled boot.
Attaching a waiter neither runs a probe nor schedules a reconcile. Notifications
are local to the daemon serving the state directory. Ordinary CLI commands use
that daemon; changes through an independent store have no immediate wakeup
guarantee. A later daemon reconciliation reads the persisted state.

For a specific reboot, `vm wait node --operation <power-operation-id>`
prints the terminal power operation, including its status and any failure.
An already terminal operation returns immediately. Both forms produce JSON,
default to a two-minute timeout, and end when the client disconnects.
