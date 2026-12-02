<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Design contract

## Product and lab shape

- The user-facing executable is `vm`.
- `vm` is a local-first lab infrastructure tool. Machines are execution
  primitives; images, networks, services, readiness, and cross-host links are
  composed to build the operator-facing lab.
- A lab is a conceptual environment, not a durable resource, CLI noun, or
  stack YAML field. One lab may use multiple host-local stacks and state
  directories. See [lab-model.md](lab-model.md).
- Each host owns its state independently. `vm` does not provide global lab
  state, host scheduling, machine migration, or implicit placement. Operators
  choose the host for every stack or imperative machine.
- V0 controls QEMU directly and uses QMP for runtime lifecycle operations.
- Stateful CLI commands cross an owner-only local socket to the per-user
  `vm daemon` service. The daemon executes each command in a goroutine while
  keeping the public CLI and direct-QEMU backend semantics unchanged. See
  [runtime-daemon.md](runtime-daemon.md).
- Durable state is owned by `vm`; callers do not edit it directly.
- `vm --state-dir <path> <command>` overrides the persistent state directory
  for that invocation. Otherwise the nearest ancestor `.vm.cfg` may set a
  project-relative `state-dir`; `VM_STATE_DIR`, the daemon-registry default
  selected by `vm state default`, and then the platform user configuration
  directory provide the remaining fallbacks. Project config is strict YAML and
  unknown global settings fail closed. See
  [project-config.md](project-config.md).
- `vm state rm <id>` is an ID-only destructive registry operation. The daemon
  serializes it against command and BMC access, rejects live or transitional
  machine or network runtime state, unsafe directory shapes, and either
  canonical global directory. It deletes eligible state contents and removes
  the registration only after deletion succeeds.
- Durable state lives in the internal SQLite database `state.db`. Ordered
  Goose SQL migrations are embedded in the binary and applied transactionally
  when the store opens. An existing older schema receives a verified,
  owner-only SQLite rollback point before migration starts; unknown future
  versions fail closed. The database is not a supported user-editing API. See
  [state-migrations.md](state-migrations.md).
- State opened through `sudo` retains the invoking user's ownership. Database,
  WAL/SHM, and lock ownership is restored through the validated state-directory
  descriptor before initialization succeeds and is retried during failed
  initialization cleanup. Close reports the first cleanup failure and retains
  every later ownership or descriptor-close failure as related context.
- Machine updates preserve the UUID-keyed machine row and synchronize its
  owned environment, NIC, publication, runtime, probe, and observation records
  in the same transaction. Deleting the parent row is reserved for machine
  removal, so ordinary lifecycle transitions cannot trigger delete cascades or
  invalidate independent foreign-key references.
- Machines and networks receive UUIDs. Commands accept an exact UUID or any
  unique UUID prefix. Image versions instead have Docker-style SHA-256
  identities; commands accept a full hash or unique hash prefix.
- An image name has monotonically increasing integer versions and points to its
  latest successfully published version. `vm image` and `vm image list` list
  every hash, name, version, artifact size, creation timestamp, and current-name
  target. Managed sizes are the persisted immutable disk artifact byte length,
  shown with deterministic IEC units; they are not virtual capacity or allocated
  filesystem blocks. Unmanaged legacy artifacts show `-` because their size was
  not recorded. Listing does not inspect artifact files. Passing `-q` prints
  full version hashes only.
- `vm tag <source> <target>` and `vm image tag <source> <target>` resolve the
  source by image name or hash and atomically advance the target name to that
  immutable artifact. Moving an existing target creates its next catalog
  version without copying image data; tagging a target already selecting that
  artifact is a no-op. Existing machines remain pinned to their recorded image
  versions.
- `vm image rm <name>` deletes every version of a name. Deleting by hash
  deletes every name version backed by that content-addressed artifact and
  moves affected names back to their newest remaining versions when possible.
  A referenced version cannot be deleted normally;
  the error lists every dependent machine. `--force` kills running dependents,
  removes all dependent machine records and overlays, and then deletes the
  selected version or name. Multi-target deletion is processed left to right.
- `vm image prune` removes only non-current versions that are not pinned by a
  machine. Image deletion and pruning reclaim their exact artifacts;
  already-missing artifacts do not prevent catalog cleanup.
- `vm system prune` removes unused, non-current image versions and saved
  image-build failure bundles from the selected state directory. `-a` or
  `--all` also removes unused current versions and their tags. Both forms
  preserve images used by any machine and required backing disk layers, and leave
  machines, networks, and volumes intact. See [cleanup
  commands](subcommand-debug-logs.md#clean-up-saved-failures-and-unused-images).
- `vm ps` lists running and frozen machines. `vm ps -a` (or `--all`) also
  includes stopped machines. Add `-q` to print only canonical machine UUIDs.
  For bulk cleanup after stopping the machines, use `vm rm $(vm ps -a -q)`.
  Passing `-f` to `vm rm` immediately terminates running or frozen targets
  before removing them.
- `vm ps --columns <names>` selects and orders text fields, overriding the
  nearest `.vm.cfg` `output.ps.columns` preference. `disk-used` is fresh host
  allocation for the machine-owned writable overlay only; `disk-capacity` is
  its guest-visible virtual capacity. `vm ps --format json` ignores text-column
  preferences and returns complete machine snapshots with both observations.
- `vm run <image>` starts a VM in the background and prints its ID.
  `--detach` (or `-d`) selects this mode explicitly. Use
  `vm run --attach <image>` to open the serial console after startup.
  Type `~.` at the start of a line to leave the console and keep the VM running.
  Reconnect with `vm machine console <machine>`.
- `vm shell <machine>` opens an interactive shell over a host-private transport
  and must not require the caller to know the guest IP address. Supplying a
  `--` followed by a command and its arguments after the machine, for example
  `vm shell workload -- cat /proc/1/status`, executes that command without
  allocating a TTY. Standard input, standard output, standard error, and the
  remote command's exit status flow through the system SSH client. Inline
  commands without the `--` separator are rejected.
- `vm cp <source> <destination>` uses Docker's basic copy shape. Exactly one
  operand must be a machine path written `<machine>:<path>`; the other is a
  local path. Both local-to-machine and machine-to-local copies accept files or
  directories. Relative local paths resolve from the invoking shell's working
  directory, while guest paths with or without an initial `/` resolve from the
  guest filesystem root. A local path containing `:` must be explicit, such as
  `./file:name` or `/tmp/file:name`. The machine must be running. Machine-to-
  machine copies and Docker's `-` tar-stream form are rejected before transfer.
  The host OpenSSH `scp` client reaches guest SSH through the same private vsock
  proxy as `vm shell`, recursively copies directories, and preserves times and
  file modes without requiring guest network egress.
- `vm logs <machine>` prints the managed guest serial-console log;
  `vm logs --follow <machine>` follows appended output. QEMU replaces the log
  at each boot inside the validated owner-only runtime directory.
- `vm machine console <machine>` connects the user's terminal to the running
  machine's bidirectional serial console. When both input and output are
  terminals, it uses an alternate-screen TUI with a centered, responsive
  terminal-emulator panel and a fixed one-row metadata bar. The bar identifies
  the machine and displays the local escape commands while guest VT sequences
  remain confined to the panel. The TUI restores the prior terminal mode on
  every exit path. Non-terminal streams retain direct byte forwarding.
  OpenSSH-style escapes are recognized only at the beginning of a line: `~.`
  disconnects, `~~` sends a literal `~`, and `~?` shows local help. The live
  console does not replay earlier boot output; `vm logs` remains the durable
  history interface. Machines started by an older runtime must be restarted
  once to create the managed console socket.
- Each machine has a stable, non-reserved AF_VSOCK CID. QEMU exposes
  `vhost-vsock-pci`; `vm shell` runs the system SSH client through `vm`'s own
  AF_VSOCK proxy and manages its private key. Guest host keys are ephemeral by
  default: `vm shell` neither verifies nor persists them, so reinstalling or
  replacing a guest does not require known-host cleanup. This default fits
  vmctl's trusted-host model. The session runs over the local vsock transport,
  not the guest network, so there is no network path for a man in the middle,
  and anyone who controls the managing account could edit a trusted-key file
  anyway. Guest OS identities are also expected to change whenever a machine
  is reprovisioned. Setting `ssh.strict-host-key-checking: true` in `.vm.cfg`
  (see [project-config.md](project-config.md#guest-ssh-host-keys)) adds host
  key verification as defense in depth for long-lived, desktop-like guests
  with stable host keys: `vm shell`, `vm cp`, and SSH command readiness probes
  then trust only `ssh/identity.known_hosts` in the state directory and refuse
  a guest whose host key it does not list. `vm` reads that file but never
  writes it, and its presence alone changes nothing.
- `vm image build` (and its compatible `vm build` spelling) supplies
  `PKR_VAR_vm_ssh_authorized_key` and the matching
  build-only `PKR_VAR_vm_ssh_private_key_file`. A shell-capable image must
  declare those variables, install the public key for the manifest's explicit
  `vm.ssh_user`, and bridge guest vsock port 22 to its loopback SSH service.
- Stack VM `env` maps accept literal `value` entries and `valueFrom.env`
  references resolved from the `stack up` process before mutation. `vm`
  persists resolved plaintext values with the machine and attaches a
  machine-owned NoCloud seed that writes a root-only `/etc/vm/environment`
  before optionally invoking the image's `/usr/local/libexec/vm-first-boot`
  hook. Environment drift requires recreation; it never silently edits a
  running guest. See [guest-environment.md](guest-environment.md).
- `--wait-ready` uses the image or machine's explicit readiness probe. It fails
  before launch when no readiness probe is registered. SSH is one provider,
  not a universal guest requirement. An SSH probe on a network-boot image must
  still observe the installer-to-installed-disk reboot boundary.
- Readiness and health are explicit, provider-neutral guest observations.
  Runtime state remains separate, and the runtime daemon performs no
  background health monitoring. See [health-probes.md](health-probes.md).

## Networking

- A `vm` network is a flat Ethernet segment only. It does not implicitly run
  DHCP, DNS, PXE, routing, or NAT.
- A network pair joins exactly one managed network on one host to one managed
  network on a second host over WireGuard and VXLAN. Guests on both sides share
  ordinary Ethernet semantics, including DHCP, ARP, broadcast, and non-IP
  traffic. The pair remains separate from stack ownership and YAML. See
  [cross-node-networks.md](cross-node-networks.md).
- Architecture-native placement is the preferred cross-host lab workflow:
  aarch64 guests run on arm64 hosts and x86_64 guests run on amd64 hosts, while
  a selected paired network hides the host boundary from guest networking.
  Pairing does not schedule, move, or synchronize machines.
- A private host/DPU link uses the same ordinary network model. A stack can
  declare only the intended host and DPU attachments without requiring a
  special point-to-point type. Separate host-link and fabric networks remain
  isolated in the host; a behavioral DPU joins them only through its guest
  dataplane, such as OVS.
- `--network <name>` is repeatable and its order is the stable guest NIC order.
  Omitting it creates one attachment to the network named `default`.
- `--ip <network>:<CIDR>` and `--mac <network>:<MAC>` assign intent to one
  attachment and are repeatable. The network qualifier is always required.
- Each managed attachment has a stable MAC derived from the machine UUID and
  immutable network UUID. `vm create`, `vm run`, and stack `nics` entries may
  override it when a lab protocol needs a predeclared identity. MACs are
  normalized to 48-bit unicast form; duplicate MACs within a VM or on the same
  managed network are rejected.
- Ordered NIC state stores the immutable network UUID, display name, normalized
  MAC, and optional IP intent. IP intent is persisted metadata and does not by
  itself configure an arbitrary guest.
- NAT gateways, DHCP servers, PXE servers, and DNS servers are ordinary VMs
  with explicit roles.
- `--allow-egress` appends a host-provided egress NIC after all managed NICs,
  backed by QEMU's built-in userspace network stack; that backend name is not
  public CLI.
- `--allow-egress` does not alter the ordinary L2 network and does not place a
  VM on the host's physical LAN.
- A VM-owned managed network link may connect one managed network export to
  one existing administrator- or CNI-owned Ethernet interface. It validates
  but never deletes, renames, moves, addresses, reroutes, or changes the MTU
  of that external interface. Directly adopting an administrator-owned bridge
  remains unsupported. Explicit host access remains distinct from
  host-provided egress.
- The underlay preserves Ethernet semantics so guests may run overlays such as
  Calico VXLAN. `vm` owns underlay MTU validation and propagation.
- `vm network export <network>` publishes one stable host veth for a managed
  bridge. One durable export identity is retained per network in SQLite while
  link presence remains observed runtime. `vm network unexport <network>`
  removes host access but preserves that identity. Export and unexport require
  explicit host `CAP_NET_ADMIN`; the CLI never elevates itself. See
  [network-exports.md](network-exports.md).
- `vm network link create --interface <interface> <network>` composes a stable
  export with a stable, aliased VM-owned bridge and the selected existing L2
  interface. Saved presence/absence intent permits explicit reconciliation of
  missing runtime and interrupted removal. One network and one external
  interface may each belong to only one link. See
  [network-links.md](network-links.md).

## Images and extensibility

- `vm image build -t <tag> <directory>` creates a root image;
  `--from <image>` or a recipe-owned literal `local.vm_from` creates an
  immutable QCOW2 layer on a managed parent. `vm` inspects recipe metadata
  through Packer, resolves only the selected local catalog, and never builds
  or pulls a missing parent. Repeatable `--arg NAME=VALUE` options become typed
  Packer variables rather than shell fragments. See
  [image-layering.md](image-layering.md).
- Every successful build is copied into a new owner-only directory beneath the
  selected state directory before its name is advanced. On supporting
  filesystems, publication preserves zero-filled ranges as sparse holes while
  the recorded byte size and content digest continue to cover the complete
  logical byte stream.
  Publication also records the version identity hash, version counter, and
  timestamp. Published artifact paths are never reused or modified in place.
- New image hashes cover disk content, parent identity, QCOW virtual size, and
  functional boot/runtime metadata but exclude the name, local version,
  timestamp, path, and internal database ID.
  Identical rebuilds therefore advance the local version while sharing one
  immutable artifact. See [image-transfer.md](image-transfer.md).
- `vm image save` (alias for `vm image export`) writes a verified,
  zstd-compressed `.vmi` chain by name or hash. With `--flatten` it writes a
  standalone sparse QCOW2 as one layer without registering the derived image.
  `vm image load` (alias for
  `vm image import`) verifies every layer and atomically publishes the
  artifact's top hash under a locally allocated name version. Moving an
  existing name requires `--replace`.
- Creating or running a machine resolves its configured image name to the
  current version once. The machine retains the human-facing name and pins the
  resolved version identity for its qcow2 backing chain. Later rebuilds advance
  the name for future machines without rebasing existing overlays.
- Machine registration and image deletion are serialized in the state
  transaction and linked by a restrictive foreign key. A concurrent creator
  either registers first and blocks deletion, or loses the race and discards
  its unregistered overlay.
- Start verifies state-owned backing bytes against their recorded size and
  digest. Image registrations from database schema 5 migrate as explicitly legacy versions;
  their existing paths are retained and checked for presence. Any new build is
  refused while a machine depends on a legacy external artifact, preventing a
  builder from overwriting an active pre-migration backing file.
- Every build directory has one ordinary Packer entrypoint named
  `Image.pkr.hcl`. Packer runs from that directory, so template files, build
  assets, and outputs are local to the build target.
- A child entrypoint may declare exactly one `local.vm_from` that resolves to a
  non-empty string. Supplying
  `--from` at the same time is rejected instead of overriding recipe metadata.
- Runtime metadata is carried by reserved Packer locals and read through
  `packer inspect -machine-readable` before the build begins.
- Versioned readiness and health defaults are carried atomically in the
  `local.vm_probes` value. Missing metadata does not imply SSH support.
- `local.vm_format`, `local.vm_arch`, `local.vm_cpu_model`, `local.vm_cpus`,
  `local.vm_memory_mib`, `local.vm_boot_once`, and `local.vm_ssh_user` carry
  optional string-valued runtime defaults. Format, architecture, vCPUs, and
  memory default to `qcow2`, `x86_64`, `2`, and `2048` when their locals are
  absent. A child layer inherits its parent's CPU model when
  `local.vm_cpu_model` is absent. For exactly one successful build target, `vm`
  selects its final non-empty file artifact from
  `packer build -machine-readable` and requires that artifact to contain one
  disk. Templates do not emit a sidecar manifest or declare a magic disk path.
- Running an image creates a writable qcow2 overlay; the pinned version
  artifact remains immutable. Cloning a stopped VM uses `qemu-img convert` to
  make an independent disk rather than sharing the source's writable storage.
- QCOW2, rather than `vm`, captures sectors changed during a layered Packer
  build. A child may grow virtual capacity but cannot shrink its parent. Guest
  partition and filesystem growth remains the child build's responsibility.
- Related VM roles can be grouped as ordinary image build directories and
  declared together in an image-only stack. Explicit builds publish immutable,
  versioned images.
- Backend commands live behind Go interfaces. QEMU and Packer may be
  replaced later without changing persisted domain objects or CLI semantics.

## Process boundaries

- `vm setup` registers a user-owned `vm-daemon.service`; the service runs the
  same executable as `vm daemon`. Ordinary VM lifecycle remains unprivileged;
  host network export, unexport, and managed-link mutations are explicit
  privileged network actions.
  Explicit root invocations stay in the invoking process because the user
  daemon cannot proxy host capabilities.
- Detached QEMU processes expose QMP for later commands. QEMU and network
  anchors are direct processes rather than per-resource systemd units. Their
  PID, procfs start time, and host boot ID are persisted and must all match
  before reconciliation or teardown controls a live process. Daemon restart or
  uninstall preserves them; user-manager teardown and host reboot stop them,
  and no runtime has an automatic restart policy.
- The daemon owns one persistent SQLite Store per registered state directory.
  Orderly shutdown cancels request goroutines, waits for them, then closes the
  stores. Managed subprocesses started by a request have their own process
  group; canceling the request terminates that complete subprocess group.
- Per-machine network release is idempotent and best-effort. Every managed NIC
  has an independent TAP; TAPs and bridges are disposable kernel state, and
  their namespace may vanish concurrently with VM termination.
- Each managed network owns an isolated user/network namespace and one
  `_network-anchor` process identified by the network UUID. A multi-NIC VM may
  therefore use TAPs from several namespaces without placing unrelated bridges
  in one failure or privilege boundary. Machines, an active pair, and a visible
  export retain only the namespace for the network they consume.
- QEMU runs in the host network namespace. One private L2 TAP descriptor per
  managed NIC is opened in that NIC's network namespace and passed directly to
  QEMU; QEMU does not retain or select a shared network namespace.
- QEMU control files for new launches live under
  `$XDG_RUNTIME_DIR/vm/<machine-id>/<runtime-generation>`. Runtime generations
  are path-safe 22-character encodings of 128 random bits so the console and
  guest-agent sockets remain within Linux UNIX-socket path limits even though
  machine IDs remain UUIDs. The XDG parent, shared `vm`, per-machine, and
  per-generation directories must be owned by the effective user with mode
  `0700`; starts reject missing, permissive, wrong-owner, non-directory, or
  symlinked paths. Directory creation and stale PID, QMP, guest-agent, serial,
  and log cleanup are descriptor-relative and do not follow symlinks. Legacy
  runtimes directly under the machine directory remain discoverable.
- Durable SQLite state describes networks and machines that should exist.
  SQLite rollback-journal transactions avoid cross-process shared-memory
  mappings, while keyed Go claims and the state lock serialize focused
  mutations; no system SQLite installation is required. Kernel namespaces,
  bridges, TAPs, PIDs, and sockets are disposable runtime state and are
  recreated or reconciled by daemon background workers. Daemon-served CLI and
  BMC requests do not force catalog-wide recovery before their operation or
  queue a full sweep after every command. Startup recovery, process-exit
  notifications, and a per-state-directory periodic fallback own global
  convergence (`reconciliation.interval` in `.vm.cfg`, default `30s`). Lifecycle
  requests recover only their selected targets before the operation; list and
  diagnostic reads skip synchronous recovery and report saved state. Failed
  process-watch registration can leave a dead guest listed as running. Commands
  queue asynchronous watch refreshes, which check process identities and can
  request recovery for missed exits before the periodic sweep. Reads do not wait
  for those refreshes or their recovery requests to finish.
  Interrupted launches, incomplete media preparation, and stack teardowns can
  also wait for that sweep when no focused recovery is triggered. Individual
  machine operations do not cancel saved stack teardown intent. Machine lookup
  resolves names and prefixes from identity rows and hydrates only the selected VM. Targeted network work
  validates anchor identity without reclaiming namespaces whose consumers may
  still be uncertain. Command completion refreshes process watches. Mutations
  retain focused validation and operation claims. In-process callers outside daemon mode
  retain request recovery, which tolerates unrelated failures but stops on
  target recovery failures. Machine and
  namespace PIDs are persisted with process start time and host boot ID as
  strong owned runtime locators. Daemon startup reconciles all state directories
  in its owner-only registry without adopting unreferenced host processes.
- The userspace egress NIC opens ordinary host sockets, so it follows wired,
  Wi-Fi, VPN, DNS, and route changes without selecting a host interface.
- On Ubuntu, the root-owned installed `vm` executable has a narrowly scoped
  AppArmor `userns,` exemption. Normal lifecycle commands never use `sudo`.

## Mutation boundaries

Non-trivial mutations validate all knowable prerequisites before effects,
recheck race-sensitive state at focused transaction boundaries, and reconcile
saved intent with independently observed runtime. SQLite transactions exclude
external I/O, and every external effect is idempotent, compensable, or durably
visible for recovery.

Domain resources remain passive saved or observed data. Named resource
services such as `MachineService`, `StackService`, `ExportService`, and
`PairingService` expose direct semantic methods and own their validation,
effect ordering, compensation, and observation. The CLI composes these
capabilities statically. Generated private keys and resolved guest environment
values stay outside diagnostics, traces, provenance, and private snapshots.

## Application and CLI boundary

The executable entry point injects a named `app.RuntimeFactory` function into
the CLI adapter. For each stateful invocation, the CLI resolves one explicit
application scope and lazily opens at most one runtime. The runtime owns its
state store and groups named application capabilities that share that scope.
Stateless help and version paths do not open a runtime, and a missing factory
or capability produces a structured unavailable error rather than a panic.

Application operations accept typed user-intent requests and return typed
responses, following the conventional shape
`Operation(context.Context, Request) (Response, error)`. They own semantic
defaults, resource resolution, canonical desired-state construction,
reconciliation, mutation ordering, and recovery. The CLI owns command syntax,
input acquisition, confirmation, conversion to those requests, rendering, and
exit-status mapping. Application packages never import `internal/cli` or an
urfave command type.

Machine creation was the first migrated vertical slice. Its application
service resolves selected images and networks, generates identity and creation
time, normalizes NIC intent, resolves the canonical machine specification, and
invokes the lifecycle mutation. The CLI reads any selected probe override
file, converts flags into the typed request, calls the capability, and renders
the returned machine ID. Machine listing, cloning, lifecycle transitions, and
multi-target destruction follow the same boundary; partial destruction results
are returned with an error so the CLI can render every completed target before
the terminal diagnostic. Stateful CLI handlers use named application
capabilities; the runtime keeps its shared store private to application and
resource-service composition.

Saved configuration remains authoritative intent while process, kernel, peer,
and probe observations are independently derived. Multi-resource stack and
multi-target commands may retain successful partial progress, but retries must
converge through canonical identity and ownership. The complete contract,
current workflow inventory, failure behavior, and recovery guarantees are in
[operations.md](operations.md).

Machine creation resolves image metadata and stack or command overrides
through the canonical desired-state model described in
[machine-specification.md](machine-specification.md). Runtime and observation
fields remain outside that specification.

## Device resource retirement and reclamation

Accepted design for guest-visible device resources (2026-10-04). The mlx5 model
implements this lifecycle for userspace HWS objects, RTC flow tables, hairpin
queues, and UARs. Other resource families retain their existing dependency
checks; this is not a claim that every resource uses reference counting.

Use explicit retirement and incoming reference counts, followed by deterministic
reclamation. Do not depend on Go garbage collection or finalizers to release
guest-visible resource IDs, quotas, or hardware-model state.

Resources have three states: **live**, **retired**, and **reclaimed**. A live
resource may have zero incoming references and must remain allocated until its
owner explicitly destroys it. A forwarding reference is not ownership of its
target; traversing it does not authorize destruction of that target.

1. Validate the destroy request, including ownership and object identity, before
   changing state. Retire only the explicitly requested resource (or resources
   explicitly covered by an owner teardown), not everything reachable from it.
2. Mark the resource retired before walking its outgoing references. Retired
   resources reject new references, programming, and packet execution. Detach
   each outgoing edge exactly once and decrement the target's incoming count.
   Retirement must proceed even when the retiring object's incoming count is
   nonzero; waiting for zero before detaching edges preserves cycles.
3. Enqueue each retired resource whose incoming count reaches zero. Drain that
   worklist to reclaim storage, return quota, and release its reserved ID.
   A target reaching zero while still live is not reclaimed. A previously
   retired object must never detach its edges or decrement counts a second time.

This separates logical destruction from physical reclamation. Keep retired
objects in a reservation/tombstone registry until reclamation, outside ordinary
live-object lookup. Their IDs and capacity remain reserved while references
exist, preventing stale references from resolving to a new allocation with the
same ID. Existing references to a retired object cannot execute it. In-flight
work must either be cancelled safely or hold an explicit reference until it
finishes; reclamation must account for those references too.

Reference creation, replacement, retirement, and worklist processing must be
serialized with the model's command and packet execution. Acquire references
only to live targets; validate replacements before publishing edge/count changes.
Handle repeated destroy requests without double release. Map logical retirement
and repeated requests to the relevant command's documented response semantics;
do not claim firmware compatibility solely from this internal design.

The motivating mlx5 crash retained a same-owner cycle:
`flow table 242 -> RTC 1 -> STC pool 2048 -> flow table 242`. The STC pool also
referenced the 32,768-counter allocation. Returning `BUSY` at every incoming
reference prevented kernel cleanup from making progress. Under this design,
each explicit retirement detaches its outgoing edges, allowing the retired cycle
to drain as its members receive destroy requests. Reference counting without
retirement does not collect cycles. Increasing resource limits only delays
exhaustion and is not the cleanup fix.

Required validation includes the captured cycle and driver cleanup/retry order,
multiple destruction orders, shared targets, isolation between owners, live
objects with zero incoming references, repeated requests, rejected references to
retired objects, in-flight work, and ID/quota reuse only after reclamation. Live
acceptance must load vendor DOCA rules, crash OVS, and demonstrate successful
replacement-process allocation without a device reset or increased resource
limits. Log retirement, released edges/counts, reclamation, and remaining blockers.

Validation on 2026-10-04: the mlx5 module suite passes, and focused lifetime
regressions pass ten runs with the race detector. Three consecutive Spark DPU
trials loaded vendor DOCA offloads, sent SIGABRT to OVS, and observed replacement
processes restore DOCA offloads on the same DPU boot. Both PFs released their old
user contexts and full counter pools, without increasing limits. A final trace
snapshot contains 6,729 retirements and matching reclamations, with no pending
retired objects or exhausted counter allocations.

Qualification caveat: an earlier trial encountered repeated vendor OVS faults
in its interface-statistics database update path. Restarting the local OVS
database service restored operation; its underlying cause is not established.
The three passing trials occurred afterward, with no database restart between
trials. Preserve this distinction when reporting the result: resource cleanup
passed, but the earlier OVS database failure is not explained by this fix.
