<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Project configuration

`vm` searches for the nearest `.vm.cfg` file, starting from the current
directory normally or from an explicitly selected state directory. The file is
strict YAML and supplies project-wide defaults for global CLI behavior.

A project selects one host-local state directory; it is not a global lab
identity. A cross-host lab uses independently managed project configuration or
explicit state selection on each host. Network pairing joins selected network
runtime, but does not merge the projects, databases, image catalogs, or stack
ownership. See [lab-model.md](lab-model.md).

```yaml
state-dir: .state
log-level: info
default-registry: registry.example.com
output:
  ps:
    columns: [name, status, cpus, memory, disk-used, disk-capacity, ips]
timeouts:
  database-lock: 30s
  runtime-launch: 10m
  power-request: 3m
```

Relative `state-dir` values are resolved from the directory containing
`.vm.cfg`, not from the caller's current subdirectory. This lets every command
within a project share one state database while still allowing commands to run
from nested directories.

State-directory precedence, from highest to lowest, is:

1. `--state-dir` on the current invocation.
2. `state-dir` in the nearest `.vm.cfg`.
3. `VM_STATE_DIR` in the process environment.
4. The default selected with `vm state default`.
5. The platform user configuration directory.

Removing the selected directory with `vm state rm <id>` clears the saved
default. The next command without a higher-precedence selection uses the
platform user configuration directory.

The CLI resolves this precedence before constructing the state store, managed
network runtimes, or state-bound probe providers. No state-dependent service is
first constructed against a lower-precedence path and then rebound.

Without `--state-dir`, configuration discovery starts in the caller's current
directory and walks upward. With `--state-dir`, discovery starts at the
resolved state directory and walks upward instead. This lets a project check in
`.vm.cfg` beside its ignored `.state/` directory while commands from any
working directory still select the associated defaults. A `.vm.cfg` directly
inside the state directory takes precedence over one in a parent directory.
The explicit option controls the selected state directory even when the loaded
file also declares `state-dir`.

Unknown keys, empty values, malformed YAML, and multiple YAML documents fail
closed. Paths are not subject to shell or environment-variable expansion.

## Compression

Images, device packages, and stack snapshots share vmctl's compression settings.
New artifacts use zstd; existing gzip artifacts remain readable. Configure new
writes in `.vm.cfg`:

```yaml
compression:
  level: fastest
  workers: 4
  parallel-blocks: true
```

These are the defaults. `level` accepts `fastest`, `default`, `better`, or `best`.
`workers` accepts integers from 1 to 32. `parallel-blocks` enables compression of
independent sections concurrently; it has no effect with one worker. Higher levels
trade CPU time for smaller output. More workers increase memory and CPU use per
stream; concurrent image-layer transfers can have several streams active at once.
Use `workers: 1` to reduce resource use.

The CLI copies these values into `VMDConfig.Compression` for each daemon request.
There is no mutable process-wide compression configuration. Reader settings are
independent of these writer choices, so changing them does not prevent reading an
older artifact. The codec is identified by the artifact's format or OCI layer
media type, not by the project's current configuration.

New zstd image/device/stack layers require a reader that supports them; older
vmctl versions that only accept gzip layers must be upgraded. The daemon request
configuration version also changes, requiring matching client and daemon builds.

The shared `internal/compress` package owns `Format = "zstd"`, codec selection,
and decoding of legacy gzip. Its zstd implementation is
[`github.com/klauspost/compress`](https://github.com/klauspost/compress/blob/v1.20.3/LICENSE),
under the BSD 3-Clause license. Artifact callers use standard Go I/O interfaces.

## Machine list output

`vm ps` lists running and frozen machines. Use `vm ps -a` or `vm ps --all`
to include stopped machines in table, JSON, or quiet output. Status is read
from saved state; listing does not synchronously check process liveness or run
lifecycle recovery. A guest that has just exited may still appear as running.
Daemon commands also queue asynchronous process-watch refreshes, which can
detect a missed exit and request recovery before the next periodic sweep.
The current list response does not wait for that recovery to finish. See
[Daemon reconciliation interval](#daemon-reconciliation-interval).

The same column configuration applies to `vm machine ls`. Across resource
groups, use `--format json` for scripts and `--format text` for a human-readable
view. Existing default formats are preserved. For example:

```sh
vm machine ls -a --format json
vm image ls --format json
vm network ls --format json
vm volume inspect --format json data
vm stack inspect --format json lab
```

The optional `output.ps.columns` list selects and orders the human-readable
columns printed by `vm ps`. Supported names are `id`, `name`, `image`,
`created`, `status`, `desired`, `state`, `reconciled`, `health`, `cpus`, `memory`, `disk-used`, `disk-capacity`,
`networks`, and `ips`. The setting must contain at least one unique supported
name. Without it, `vm ps` retains its compiled default columns.

Use `vm ps NAME` to follow a machine through a reboot, including while stopped.
For example, `watch -n 1 vm ps --columns name,desired,state,reconciled target`
shows the desired state, last committed observation, and its age. A reconcile
acknowledgement, boot completion, or completed force stop records an observation. A machine without a recorded pass shows
`never`. JSON exposes the timestamp in `last_reconciled_at` and uses `null`
before the first pass. The state column falls back to the saved lifecycle state until
a pass records an observation. JSON includes `last_observed_state` when available. Use `vm ps --format json --no-disk` to skip per-machine
disk probes. The default `status` column includes uptime. The timestamp
advances on a completed reconcile and can stay unchanged for hours on a healthy
VM. A guest shutdown can leave desired state running and last known state stopped.

`vm inspect NAME` returns the current snapshot immediately when the machine
has no active background job. Otherwise it joins the active worker until it
commits an observation or the inspect timeout expires (the configured
reconciliation timeout, 30 seconds by default). If newer intent supersedes an
observation before commit, the waiter stays attached through the retry. A retry
can use a longer execution budget requested by a pending BMC operation.
Worker shutdown also releases the wait and inspect rereads saved state.
Canceling inspect ends only the wait. Use `vm inspect NAME --no-wait` or
`vm ps NAME` for an immediate snapshot during a reconcile. While a machine
is retrying, the RECONCILED column shows its consecutive failure count beside
the observation age. JSON exposes this as `reconcile_failures`. This count
belongs to the running daemon and clears after success or daemon restart.

In a BMC terminal, `vm-bmc-virsh reset power-target` acknowledges acceptance.
Use `reset --verbose power-target` to print the acknowledgement when redirecting
output. Use `power-query power-target` to inspect the latest power operation.

An explicit command option overrides the project setting:

```sh
vm ps --columns name,status,cpus,memory,disk-used,disk-capacity
```

`disk-used` is the host storage currently allocated to the machine-owned QCOW
overlay. It deliberately excludes immutable backing-image layers shared with
other machines, so adding the column across machines does not repeatedly count
the same library storage. `disk-capacity` is the virtual block-device capacity
visible to the guest. Neither value reports usage inside guest filesystems;
obtaining that would require guest access and interpretation of its partition,
filesystem, or volume layout.

Selecting either disk column performs a fresh host-side disk inspection. Other
text views retain the inexpensive list path. `vm ps --format json` always
requests the fresh disk observation and emits an object with a `machines`
array containing the complete machine snapshots; configured text columns do
not filter JSON. Fresh disk observations do not perform lifecycle recovery or
make the saved machine status a live process check.

`vm ps -q` remains the stable machine-readable stream of canonical machine IDs
and ignores the configured text columns. `--quiet` cannot be combined with
`--columns` or `--format json`, and explicit `--columns` cannot be combined with
`--format json`.

The foreground CLI resolves this display preference and forwards it as command
intent. It is not daemon behavior and is not retained in the daemon's
state-directory configuration registry.

## Default image registry

The optional `default-registry` setting is one explicit registry host, without
a URL scheme, repository path, credentials, tag, or digest. When configured,
an image push or pull reference such as `team/image` resolves to
`registry.example.com/team/image:latest`. An explicit registry in the command
always wins, and an explicit tag or digest is preserved. Without this setting,
image references must continue to include their registry host; `vm` does not
otherwise infer Docker Hub.

The selected value is part of the immutable daemon configuration snapshot for
the request and is retained with the state-directory registration used by
daemon startup reconciliation and guest-originated BMC requests.

## Guest SSH host keys

`vm shell`, `vm cp`, and SSH command readiness probes reach guests through
`vm`'s local AF_VSOCK proxy. By default they neither verify nor record guest
host keys. This fits vmctl's trusted-host model:

- The connection uses the local vsock transport, not the guest network, so
  there is no network path for a man in the middle.
- Anyone who controls the managing account could also modify a trusted-key
  file, so verification adds no protection against that account.
- Guest OS identities are expected to change when a machine is reprovisioned,
  which is routine for short-lived local lab machines.

For long-lived, desktop-like guests with stable host keys, host key
verification can be enabled as defense in depth:

```yaml
ssh:
  strict-host-key-checking: true
```

With the setting enabled, those commands trust only the OpenSSH
`known_hosts` file at `ssh/identity.known_hosts` in the selected state
directory, ignore the user's and system known-hosts files, and refuse a guest
whose host key that file does not list. Guests are named `vm-<machine-id>` in
it. The file must already exist as a regular file; if it is missing, the
command fails before connecting instead of falling back to unverified host
keys. `vm` reads the file but never writes it, so the operator who provisions
the guests' host keys maintains it. Without the setting, the file is ignored
even when present. The default is `false`.

The setting is part of the daemon configuration snapshot, so readiness probes
run by the daemon use the same value as the foreground command. The nearest
`.vm.cfg` decides it, like other project settings.

## Daemon logging

`log-level` selects `debug`, `info`, `warn`, or `error`; the default is
`info`. The setting is included in the immutable daemon configuration snapshot
for each request. Request goroutines use a context-scoped daemon logger, so
debug logging does not alter normal command stdout or stderr. For a user
service, inspect the records with:

```sh
journalctl --user -u vm-daemon.service
```

Debug logging includes machine runtime PID-file observations, complete saved
and observed process identities, lifecycle publication and clearing, machine
operation claim timing, and reconciliation retries. Host boot IDs and runtime
paths are included; environment values and guest payload data are not logged.

## Daemon reconciliation interval

The optional `reconciliation.interval` controls how often the daemon queues a
full background recovery sweep for this project's state directory:

```yaml
reconciliation:
  interval: 30s
```

The default is `30s`, including when the block is empty (`reconciliation: {}`).
Values use Go duration syntax, such as `750ms`, `30s`, or `2m`, and must be greater than zero; zero does not disable reconciliation.
Each state directory has its own interval. After editing `.vm.cfg`, run a
daemon-served command such as `vm ps` to refresh that directory's configuration
snapshot. The interval is measured from the previous periodic sweep, or from
first registration when no sweep has run yet. Repeated commands and
runtime-watch refreshes do not postpone it.
Sweeps are scheduled on the monitor's polling cadence and can be delayed by
foreground work; this is not a strict execution deadline. Pending watch refreshes
and directory sweeps are serviced in arrival order; a frequently due directory
rejoins behind work already waiting. Individual VM recovery retains priority
over directory sweeps. Very short intervals increase recovery work; they do not
make recovery instantaneous.

Startup recovery and process-exit recovery do not wait for this interval.
Lifecycle requests also recover their selected targets before the operation,
without running a catalog-wide pass. List and diagnostic requests skip recovery
and report saved state. If a process-exit watch cannot be registered, `vm ps`
and `vm inspect` may temporarily report a dead guest as running. Daemon commands
queue asynchronous watch refreshes before execution and after completion. A
refresh checks saved process identities and can request machine recovery for
a missed exit without waiting for the periodic sweep. A later read may therefore
show the updated state, but reads do not wait for that recovery or guarantee
that the next response is current. Periodic recovery remains the fallback when
no command or process-exit notification triggers the relevant work.

Interrupted launches, incomplete media preparation, and pending stack teardowns
can wait for the next periodic sweep when no target operation or process-exit
notification triggers the relevant recovery. A machine operation does not cancel
a saved stack teardown; the background sweep can still remove that stack.
Repair operations such as force-restart, kill, destroy, and stack down retain
their own cleanup path so broken intent cannot prevent repair. In-process
operations outside daemon mode retain synchronous recovery without a background
timer.

This interval is independent of `timeouts.reconciliation`, which limits how
long a reconciliation pass may run. It is not bounded by the action or request
timeouts. Existing project files retain the 30-second interval, and older
persisted daemon configuration snapshots are upgraded to that default while
preserving their other settings. This adds request configuration version 6;
upgrade both client and daemon together and restart `vm-daemon.service`.

## Daemon timeouts

The optional `timeouts` map controls daemon-owned operation ceilings. Values
use Go duration syntax, such as `750ms`, `30s`, `10m`, or `2h`. Every value
must be greater than zero. `action` cannot exceed `request`, and every other
timeout cannot exceed `action`.

| Setting | Default | Bounds |
| --- | ---: | --- |
| `request` | `24h` | One client-to-daemon request, including its command goroutine |
| `action` | `12h` | One daemon-owned CLI action |
| `reconciliation` | `30s` | Runtime reconciliation within an action |
| `startup-reconciliation` | `30s` | Startup reconciliation for one registered state directory |
| `image-validation` | `2h` | Image-chain and artifact validation |
| `image-build` | `12h` | Image builder execution |
| `image-pack` | `2h` | Image archive creation |
| `image-unpack` | `2h` | Image archive extraction |
| `image-pull` | `2h` | Registry image pull |
| `image-push` | `2h` | Registry image push |
| `disk-clone` | `30m` | Machine disk cloning |
| `runtime-launch` | `5m` | Hypervisor launch and initial runtime observation |
| `graceful-shutdown` | `5m` | Graceful guest shutdown |
| `forced-shutdown` | `30s` | Forced runtime shutdown |
| `runtime-control` | `2m` | Runtime pause, resume, and stack transitions |
| `runtime-observation` | `30s` | Hypervisor, network, and pairing observation |
| `network-operation` | `2m` | Host network changes |
| `network-namespace-stop` | `5s` | Confirming a network namespace anchor exited after `SIGTERM` |
| `database-lock` | `5s` | Waiting for the state database lock |
| `publication` | `30s` | Machine and image publication |
| `power-request` | `5m` | One guest-originated BMC power or boot-device operation |
| `cleanup` | `2m` | Rollback and destructive cleanup |
| `finalization` | `30s` | Durable final state updates |

Unspecified settings retain their compiled defaults. Setting a shorter phase
budget does not extend its enclosing action or request.

The CLI loads and validates one complete daemon configuration snapshot before
dispatch. The daemon validates that same versioned snapshot and passes it
unchanged to the request goroutine, so edits to `.vm.cfg` cannot partially
change an operation already in flight. Each daemon-accepted dispatch also associates the
snapshot with its state directory. Guest BMC requests and daemon-startup
reconciliation use the most recently registered snapshot because they do not
originate from a normal CLI request.

An explicit `--state-dir` overrides only the file's `state-dir` setting. The
nearest configuration's `default-registry`, `log-level`, and `timeouts` remain
part of the request snapshot sent to the daemon.

### Existing stack SSH identities

On upgrade, vm imports the existing global SSH private key into the keys table
and associates previously unbound stacks with that key. Existing stacks keep
their guest access without SSH connections, guest changes, or key rotation.
Stacks that already have dedicated keys keep them; newly created stacks receive
independent keys. The imported key is marked `default=true` in the keys table. Standalone VMs
and image builds resolve that default key from the database; new stack keys
have `default=false`. A unique index allows at most one default. Fresh state
creates its default key in the database. The old global file is only an upgrade
input and is no longer used after migration. Files under `ssh/keys/<id>/` are
regenerable SSH-client caches; the database owns the key material.

A database backup made before key import does not contain the old private key.
Keep its matching `ssh/identity` file when upgrading or restoring that backup.
If the table already contains the matching key, migration can recover it using
the public key recorded for a legacy guest. If neither source supplies the
required private key, migration stops with recovery instructions rather than
changing the guest's identity.

After the default-key migration, a consistent database backup contains both the
default and stack private keys. SSH identity recovery then needs no legacy file
or cached key files. This covers SSH credentials only: restoring a complete VM
still requires its disks and other assets, and known-hosts policy remains local.

## Snapshot capture settings

Configure the maximum number of machines captured together in `.vm.cfg`:

```yaml
snapshot:
  capture-workers: 2
  migration-bandwidth-mib: 1024
```

The default is two; values from one through eight are accepted. One preserves
serial capture and is useful for benchmarking or limiting storage contention.
Every machine and shared device is frozen before workers start. Each worker
captures one machine's disk, execution state, TPM, and auxiliary files. A failure
cancels the other workers and waits for their cleanup before releasing claims;
no incomplete bundle is published. Machines remain frozen on capture failure.
This setting is independent of compression workers. Client and daemon must both
be upgraded to use the new request configuration version.

Checkpoint logs report `checkpoint stage` start/finish events with machine,
phase, duration in seconds, and success. `machine_total`, `capture_total`, and
`disk` include their nested stages: do not sum a parent with its children.
With parallel capture, summed machine time is work time, not elapsed wall time.

`migration-bandwidth-mib` limits each machine's QEMU execution-state transfer in
MiB/s (1 MiB = 1,048,576 bytes). The default is 1024; use 128 to reproduce QEMU's
previous default or 512 to reduce I/O contention. The limit is per guest, not
shared across capture workers, and does not limit disk capture or compression.
Positive integers up to 8796093022207 are accepted; zero, negative values, and
values that overflow QEMU's signed byte-rate range are rejected.

Capture applies the requested rate only after confirming the machine is paused.
It restores QEMU's previous rate after success, failure, or cancellation, and
reports cleanup failures instead of publishing a successful checkpoint. Existing
persisted configurations gain the 1024 MiB/s default on upgrade; their other
settings are preserved. This changes `.vm.cfg`, not the stack YAML or bundle format.

## Native QEMU download sources

```yaml
native-qemu:
  source-url: https://mirror.example/qemu-11.1.0.tar.xz
  source-sha256: "6ee1d1a61f68212476b27108c26da5f449dc09b626d42f8279ba0dc2e08fa858"
  qmp-wheel-url: https://mirror.example/qemu_qmp-0.0.6-py3-none-any.whl
  qmp-wheel-sha256: "5d7c5af0e9de427696e3bf72e333965c3a697929f77f6b7ddc30c989fc7b539b"
```

These optional settings select download locations for native QEMU host setup
and dependency installation. Empty values retain upstream defaults. Optional SHA-256 values default to the pinned release hashes shown above.
HTTPS mirrors and absolute `file://` URLs must supply artifacts matching those
hashes. Custom hashes change the installation cache identity. See [host setup](host-setup.md#mirrored-native-qemu-downloads).

## QEMU runtime directories and prebuilt archives

Use `qemu_runtime_path` (an absolute directory) with `qemu_runtime_build_id`
to select a preinstalled, manifest-bearing runtime. As an alternative, configure
`native-qemu.prebuilt-url` and `native-qemu.prebuilt-sha256` to install a runtime
archive. These options are mutually exclusive. With neither option, host setup
builds from the configured source and wheel. See [runtime installation and
activation](host-setup.md#native-pci-device-runtime) for commands, artifact format,
and checkpoint compatibility.
