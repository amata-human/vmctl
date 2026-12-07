<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Native virtual devices (prototype)

Use `vm device package` to publish, pull, and list prebuilt native device
packages. Use `vm device list` and `vm device inspect` to see the instances
and bindings in a stack. See [native device packages](device-packages.md).

A virtual device declaration prepares an immutable Go shared library and peer
identities. Each PCI binding creates a native endpoint inside that VM's QEMU
process. There is no separate device daemon and no guest-side transport adapter.
The guest discovers PCI configuration space, maps the declared memory BARs, and
accesses registers.

The minimal [simple device](../devices/simple) broadcasts an interrupt to its
peers and acknowledges received interrupts through BAR0. The core integration
suite uses it to exercise native PCI, pairing and interrupt acknowledgement.

Native device workers can use [scoped lifecycle services](device-lifecycle-design.md)
through `VMD` to observe host power/reset and ensure an attached chip VM is on.
The policy runs for the lifetime of its native attachment. Blocking lifecycle
calls belong in an `OnAttach` worker that is canceled and joined by `OnClose`.
A port declared with `AttachChip()` is a daemon-owned chip power endpoint; it
creates no PCI function, consumes no PCI slot, and needs no running chip VM.
A device that owns that chip's power lifecycle calls `ControlPower()` before
`AttachChip()`. Its descriptor then includes `power_control: true`; the scoped
`ChipPowerController` supports power-off, power-on, reset, and state observation
without additional stack lifecycle strings. Console access remains a separate
grant. Existing chip declarations retain their current authority.

## Stack declaration

```yaml
version: "0.5"
name: lab
devices:
  simple0:
    image: nvcr.io/<org>/<team>/device-simple:1.0.0
vms:
  left0:
    image: my-image
    devices:
      doorbell:
        source: simple0
        port: left
  right0:
    image: my-image
    devices:
      doorbell:
        source: simple0
        port: right
```

Each declaration requires exactly one of `image` or `build`. `image` is an OCI
reference with an explicit registry host and a tag or digest. `vm stack build`
and `vm stack up` use the locally cached image, pulling it for the host platform
when absent. No Go installation, compiler, or source checkout is needed to
consume an image. Registry credentials are shared with `vm image login`.

For local device development, replace `image` with `build: ./devices/simple`.
`build` is relative to the stack file and names the device's Go main package,
inside the device's own Go module.
`vm stack build` and `vm stack up` build it into the local package cache on
every run, exactly as [`vm device package build`](device-packages.md#build-a-package)
does. An unchanged module reuses the cached package without compiling. The
interface always comes from the device's setup callbacks. The
interface declares ABI version 2, the model name, and a nonempty map of
port names to PCI interfaces or `{"chip": true}` power endpoints. Each PCI port specifies its own vendor/device IDs,
class, revision, and ordered BAR sizes. Device declarations and their artifacts precede dependent VMs in
the resource order; VM `depends_on` continues to order machines. Binding both
ends of a device does not create a VM dependency cycle. Either VM can start
first. Each device port may have only one machine owner.

`vm stack build` prepares device declarations. `vm stack up` also prepares any
missing declaration before binding machines. A declaration alone starts no
process and opens no listener. `vm stack stop` stops the owning QEMUs and retains
device identity. `vm stack down` destroys machines before removing device
identity and private build artifacts, including when teardown uses the registered
stack name. Built and pulled packages stay cached for reuse. Declarations without
VMs are also discoverable and removable by stack name.

Teardown records its selected resource IDs before removing children. While it
is pending, `vm stack list` and `vm stack inspect` show `deleting`; new stack
children, device bindings, pairing changes, and machine launches are blocked.
A device keeps its identity and ownership until its artifact directory has
been removed. If cleanup fails, correct the reported problem and retry
`vm stack down lab`. The retry uses the recorded selection even if the manifest
has changed or disappeared. Use `--force` to escalate a pending graceful shutdown.
To remove additional orphans or retained volumes, finish the current teardown
first, then request that additional removal separately.

Daemon recovery resumes committed cleanup after a restart. It removes stack
registration only after the selected children have been cleaned up; intentionally
retained machines or networks keep the registration. Data volumes remain unless
`--volumes` was selected, as before.

Image declarations save the selected platform manifest digest with the device
identity. Moving a registry tag or running `vm device package pull` does not change an
existing device while its declared reference stays the same. Existing devices
can be reused offline; if their package cache is missing, recovery pulls the
saved digest.

To update a device, change `devices.<name>.image` to the new tag or digest and
run `vm stack up`. The replacement must retain the same device descriptor,
including ports, PCI interfaces, and filesystem support. All attached running
or frozen guests stop before the package switches and restart in dependency
order. The existing restart prompt applies; use `--force` for non-interactive
updates. Device identity, peer credentials, bindings, persistent device files,
and VM disks survive. A reference change resolving to the same package does not
restart guests. `stack build` caches and validates replacements without changing
the package used by existing devices.

Build declarations follow the same rules. Every `vm stack build` and
`vm stack up` hashes the device's module; an unchanged module selects the same
cached package and leaves the device and its guests alone. When the output changes,
`vm stack up` applies it exactly like a changed image reference, and
`vm stack build` stages it without applying it. Changing the build directory,
or switching between `build` and `image`, is also an update. Devices created by
earlier Vmctl versions keep their artifact until their build output changes.

After changing a binding or the device descriptor, such as its ports or PCI
interfaces, run `vm stack down`, then build and apply the stack again.
To adopt a new release under an unchanged mutable tag, pull it, tear the stack
down, and build or apply it again. Old 0.1–0.4 files keep their existing behavior; using
devices requires explicitly selecting 0.5 or 0.6.

## Device code and QEMU

The [setup and attachment API](device-interfaces.md) declares PCI hardware and
binds BAR, reset, interrupt, and optional capability callbacks. Register one setup
callback with `native.RegisterSetup(name, ports, setup)`. It receives a
`*native.Setup`, which exposes the local port and `Host()`, `Peers()`, and `VMD()`
capabilities. `value, configured := setup.Parameter("mac")` reads a host-configured
string supplied by the shared device declaration's optional `parameters` map.
All attachments, including VFs, see the same values. Metadata generation has no
instance parameters, so they must not change the declared hardware interface.
Validate device-specific values during setup and preserve factory identity in
the device's storage. Parameters are configuration, not a secret interface.

Devices that need persistent files declare and use the
[device filesystem](device-filesystem.md).

BAR callbacks receive little-endian values and offsets relative to their BAR.
Each attachment has independent model state. Declare INTx, MSI-X, or no
interrupts through setup. The peer capability is:

```go
type Peers interface {
    List() []PeerInfo
    TrySend(to PeerID, data []byte) SendResult
    TryReceive() (Message, bool)
}
```

`PeerInfo` contains an attachment ID, port name and current connection state.
`Message` contains `From` and `Data`. IDs identify attachments; several peers may
have the same port name. Membership is fixed for the attachment's lifetime and
includes disconnected peers. `List` returns a detached snapshot. Sends are
addressed explicitly and return `SendQueued`, `SendFull`, `SendDisconnected`,
`SendUnauthorized` (unknown destination), or `SendInvalid` (empty/oversized payload).
`SendQueued` means accepted into a local queue, not acknowledged by the remote
model. Payloads are copied on send; receive transfers ownership to the model.

The [core runtime](../internal/devicecore) owns configuration, authorization
enforcement, TLS, framing, queues and reconnects. Each peer has independent
bounded queues; receive polls them fairly. Ordering holds within each peer
connection, with no global order across peers. Transport configuration and
credentials are internal to Vmctl and absent from the device-facing API.

The [simple model](../devices/simple/model/model.go) uses this API to broadcast
notifications and maintain a pending interrupt. Core supports multiple peers,
including repeated port names. Stack declarations support a nonempty set of distinct
ports with exclusive attachment ownership. A three-port device connects each
attachment to the other two within one local catalog; port names have meaning
only to the model. The pairing CLI remains a two-port workflow.

A device's main package calls `native.RegisterSetup` during `init` and
`native.WriteDescriptor` from `main`, which `vm device package build` runs to record
the declared interface. The
[native bootstrap](../pkg/device/native) owns all C/Go entrypoints, handles and
shutdown. Device authors supply setup callbacks and handle registration errors.

### Host memory and DMA

Setup handlers process guest register accesses and interrupts; `Host` provides the
attachment's hypervisor services; `Peers` communicates with other attachments.
The `native` package owns registration and lifetime on behalf of Vmctl. The
daemon prepares attachments and membership, and is outside the DMA data path.

```go
type Host interface {
    Memory() (Memory, error)
}

type Memory interface {
    Read(address uint64, destination []byte) error
    Write(address uint64, source []byte) error
}
```

Call `setup.EnableDMA()` and acquire the memory capability with
`setup.Host().Memory()`, handling its error before storing it in model state.
Descriptor generation records `"dma": true` alongside `pci` and `bars` in that
port's descriptor entry. Omitting the declaration disables DMA. Package
architectures must agree on this setting.

QEMU supplies a transfer callback and the originating PCI instance's context;
the SDK wraps them as `Memory`. Transfers use that function's PCI DMA address
space, applying bus-master enablement and any configured guest IOMMU. Addresses
are guest DMA addresses supplied by the driver. Each attachment accesses its
own VM; attachments in the same VM share its RAM subject to PCI/IOMMU settings.
MMIO accesses are rejected; PCI peer-to-peer DMA is outside this interface.

Acquire `Memory` during construction, but transfer only synchronously from
BAR, reset, INTx, MSI-X, or PCI vendor-capability handlers on the frontend
thread executing that callback. Readiness and VPD handlers cannot use DMA.
Background workers cannot enter QEMU's memory subsystem. Capabilities, including
retained `Host` objects, are revoked on failed construction and close.

Transfers copy raw bytes without endian conversion, accept at most 1 MiB per
call, and reject address overflow. Empty buffers are no-ops during a live
callback. A fault can leave a partially copied buffer: handle the error before
using read data or reporting a write complete. Keep total callback work bounded.
Errors preserve frontend transaction flags as `native.DMAFault` and support
`errors.Is` against `native.ErrDMATransfer`, `native.ErrDMAUnavailable`, and
`native.ErrDMADisabled`.

DMA is an additive ABI 2 extension (`VMDeviceOpenDMA`); other ports retain
`VMDeviceOpen`. A frontend without the DMA property, or a DMA-enabled library
without the extension, fails at realization. `Host.Memory()` fails if the port
was opened without DMA support or its instance has closed.

### Frontend execution

The [native QEMU frontend](../internal/clients/qemu/native/vmctl-pci.c) calls the Go model in the
same process. It loads the library during device realization, after QEMU has
daemonized. PCI callbacks never perform network I/O. Go workers communicate with
bounded queues; a QEMU virtual-clock timer samples the interrupt level on the
QEMU thread. No Go-created thread calls QEMU APIs. The Go runtime stays loaded
until QEMU exits.

The prototype supports Linux hosts, x86_64 q35 and aarch64 virt guests, one to six contiguous 32-bit memory BARs per
attachment, and a choice of INTx, MSI-X, or no interrupts. MSI-X reserves BAR5,
leaving up to five model BARs. BAR sizes must be powers of two from 4 KiB through 1 GiB.
All BARs are non-prefetchable memory; I/O BARs and 64-bit BARs are not supported.
Attachments use the existing `vms.<name>.devices` map. Each has its own model
instance and private launch configuration. A shared hardware planner reserves
explicit `pci_address` requests and VF ranges before assigning automatic
endpoints alongside disks, NICs and controllers. Addresses use
`0000:bb:ss.f` with buses `00`–`ff`, slots `00`–`1f`, and functions `0`–`7`,
subject to machine-owned positions and the supporting topology. There is no
native-device count quota. The daemon persists positions before launch;
removing an attachment leaves surviving devices in place, and new automatic
attachments reuse the first free positions. See the
[stack specification](stack-file-specification.md) for migration and collision
behavior.

Migration and hotplug are disabled. There is no shared-memory or zero-copy assumption between endpoints. Each endpoint owns its
local register state. Messages are ordered within a connection, but messages
in flight are discarded on disconnect; there is no replay or failover. Protocols
requiring delivery acknowledgements must implement them in the device model.

## Device checkpoints

Checkpoint support is opt-in per PCI port. Register a handler during setup:

```go
if err := setup.Checkpoint(model); err != nil {
    return err
}
```

The handler implements `device.Checkpointer`:

```go
type Checkpointer interface {
    Freeze(context.Context) error
    Serialize() (json.RawMessage, error)
    Deserialize(json.RawMessage) error
    Resume(context.Context) error
}
```

`Freeze` stops and joins author-owned workers and flushes persistent writes.
The SDK gates ordinary model callbacks before calling it. `Serialize` selects
only fields the author considers safe and necessary to preserve, including
logical queue ownership and steering rules. Do not serialize host pointers,
locks, goroutines, DMA callbacks or transport handles. Recreate runtime
resources on restore. The SDK validates JSON and bounds each attachment's
combined model and BAR checkpoint to 64 MiB.

`Deserialize` runs on a newly constructed, frozen model before `OnAttach`.
Validate the complete state before applying it. The SDK retains the new
attachment's host capabilities and restores its own BAR read memory.
On resume it calls deferred `OnAttach`, then `Resume`, then ungates callbacks.
Both hooks must tolerate a failed operation being retried. Authors remain
responsible for quiescing workers that operate outside SDK callbacks.

There is no author-state version field. Stack bundles capture the exact device
library, and restore requires that implementation. In-flight traffic and
transport sessions are not part of the contract. Active VFs are supported when
the device package exports the optional
`VMDeviceOpenVFFrozen` ABI 2 extension and both PF and VF register checkpoint
handlers. External bindings are currently unsupported. Ports without checkpoint
registration
are rejected by stack checkpoint preflight. See [stack checkpoints](stack-checkpoints.md)
for capture ordering, bundle ownership and failure cleanup.

## Installing the native frontend

Install the managed runtime through host setup, then start the current daemon:

```sh
sudo vm host setup --apply --native-devices
vm setup
```

Host setup builds the pinned QEMU release with the frontend embedded in `vm`,
verifies both guest-architecture emulators, and activates it under
`/usr/local/lib/vm/qemu/current`. Native-device VMs automatically use that runtime;
no manual PATH change or source checkout is required. Reapplying setup reuses an
unchanged build. See [host setup](host-setup.md#native-pci-device-runtime) for
prerequisites and installation behavior.

On BlueField-3, the AST2600 I²C target supports IPMB replies in packet-buffer
mode with RX DMA disabled. When the receiver parks, firmware must arm its RX
buffer before clearing packet-done to acknowledge the sender. Clearing it first
can leave the transfer waiting. Raw byte-mode receive is outside this patch's
coverage.

### Building a custom frontend for development

Run `python3 internal/clients/qemu/native/test_build.py` to check release
selection and frontend build wiring without compiling QEMU. After configuring
the release tree, run `python3 internal/clients/qemu/native/check.py /path/to/qemu-11.1.0`
to compile and run the native frontend regression tests.

Use a disposable Vmctl test host for this workflow. The frontend is pinned to
QEMU 11.1.0. Install a C toolchain, Meson, Ninja, pkg-config, Python, GLib, Pixman,
zlib, libfdt and libslirp development packages there, plus Python pip, wheel and
setuptools. USB redirection also requires `libusbredirparser-dev` on Debian/Ubuntu
or `usbredir-devel` on RPM-based hosts.

The preparation script downloads the pinned release and Python QMP
tooling wheel, verifies both checksums and compiles the frontend:

```sh
vm host qemu-build /path/to/qemu-builds
sudo vm host qemu-use /path/to/qemu-builds/BUILD_ID BUILD_ID
```

To build QEMU for the integration L1 guests, build it in matching Docker
containers on the development host. This exports one managed runtime per OS:

```sh
for base in debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04 rocky-10.2; do
  scripts/build-native-qemu-container.sh "$base" "/tmp/native-qemu-$base"
done
```

For the checkout-built `vm` test, use the disposable outer VM workflow in
[`deploy-vmctl-vm`](../.codex/skills/deploy-vmctl-vm/SKILL.md). Transfer the
checkout and exported artifact directories into that outer VM, then build the
integration L1 images and run the guest checks there:

```sh
VM_INTEGRATION_BASES="debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04 rocky-10.2" \
  VM_INTEGRATION_CONTAINER=1 \
  integration/scripts/build.sh build

for base in debian-13 ubuntu-22.04 ubuntu-24.04 ubuntu-26.04 rocky-10.2; do
  integration/scripts/test-native-qemu-vm.sh "$base" \
    "$HOME/native-qemu-artifacts/native-qemu-$base"
done
```

The Docker build copies the managed QEMU directory and its BuildID out of each
container. The test helper starts a fresh TCG guest, copies in the artifact,
runs `vm host setup`, and verifies the result with `vm doctor`. Host setup
selects its package-manager commands from the available executable (`apt-get`,
`dnf`, or `yum`); an explicit override is a planned follow-up.

Save the stack above as `lab.yaml` in the checkout root and replace `my-image`
with a prepared guest image. Set the device `image` to your published package,
or use `build: ./devices/simple` to compile the checked-in model. After starting
the daemon with the native frontend in its PATH:

```sh
vm stack build -f lab.yaml
vm stack up -f lab.yaml
vm device list
vm device inspect lab/simple0
vm stack down -f lab.yaml
```

When no managed native runtime is installed, custom QEMU must be on the daemon's
execution PATH. The managed runtime takes precedence for native-device VMs when
present. Building device code
also requires Go and a C compiler. Standard QEMU does not contain `vmctl-pci`.
For image-backed devices, startup compares the selected QEMU version with the
pinned image's `runtime.qemu_versions` metadata. A mismatch emits a warning and
startup continues; a match stays quiet. See [device packages](device-packages.md)
for the version check and its limits.
Only invoke QEMU through `vm` for VM operations. The shared library and native
frontend are implementation code inside QEMU, not additional running services.

## Local three-port devices

A logical device can attach once to a host and twice to a DPU. Each binding
selects the same `source` and a distinct declared port:

```yaml
version: "0.5"
name: three-port-lab
devices:
  link:
    build: ./three-port-device
vms:
  host:
    image: host-image
    devices:
      client: {source: link, port: host}
  dpu:
    image: dpu-image
    devices:
      client: {source: link, port: dpu}
      server: {source: link, port: server}
```

An ABI 2 manifest can give each port a different interface:

```json
{
  "abi": 2,
  "name": "three-port",
  "ports": {
    "host": {
      "pci": {"vendor_id": 4660, "device_id": 4593, "class_id": 2176, "revision": 1},
      "bars": [4096]
    },
    "dpu": {
      "pci": {"vendor_id": 4660, "device_id": 4594, "class_id": 512, "revision": 2},
      "bars": [8192, 4096]
    },
    "server": {
      "pci": {"vendor_id": 4660, "device_id": 4595, "class_id": 65280, "revision": 3},
      "bars": [4096, 8192, 16384, 32768, 65536, 131072]
    }
  }
}
```

The `ports` map is the authoritative list of ports. A binding's `port` selects
both its model role and its PCI interface. Vendor and device IDs are nonzero
16-bit values. `class_id` is the 16-bit base class/subclass; the programming
interface is zero. `revision` is 8-bit. Each `bars` entry is a size in bytes,
starting at BAR0; gaps are not allowed. Each attachment gets its
own model instance, private identity, and two authenticated links. Port names
have meaning only to the model. `vm device inspect` includes the authorized
attachment IDs in `peer_ids`.

Identities are stored in the device catalog and retained across VM and daemon
restarts. A launch contains only that attachment's private key and its peers'
public certificates. Missing or inconsistent membership fails before launch.
Stopping one attachment leaves the remaining pair connected.

Three-port devices must share a catalog; `vm device pair` rejects them before changing membership.

## Pairing across hosts

Apply one stack on each host. Declare the device on both hosts, with only the
local machine's port bound in each file. Prepare declarations before `stack up`:

```sh
# Host A; its stack binds only simple0's left port.
vm stack build -f left.yaml
vm device pair offer --listen 192.0.2.10:7443 \
  --advertise 192.0.2.10:7443 lab/simple0:left

# Host B; its stack binds only simple0's right port.
vm stack build -f right.yaml
vm device pair accept lab/simple0:right OFFER_TOKEN

# Host A, using the response printed on B.
vm device pair complete lab/simple0:left RESPONSE_TOKEN

# Run the local stack on each host after the exchange.
vm stack up -f left.yaml
vm stack up -f right.yaml
```

Use a trusted channel to exchange these public tokens. They carry public
certificates, binding identities and an offer nonce; they never carry private
keys. Names may match or differ between hosts. The response must match the exact
pending offer and complementary port. Matching device names grant no trust.

The daemon's device service authorizes the pairing and persists its pinned
peer identity. The shared runtime enforces that authorization with mutual TLS
1.3 before delivering data to the model. Private launch material is written to
an owner-only runtime file; it is absent from command arguments and inspection
JSON. Local pairs use an abstract Unix socket with the same authentication.
The launch file is removed after realization, including on failed launches.
Remote pairs use TCP directly between QEMU processes; the selected listen
address/port must be reachable from the other host. No relay process is added.

Pairing changes require an unattached port. A pending offer blocks attachment
until completed or cancelled with `vm device pair cancel`. Live re-pairing and
revocation are not implemented: tear down the local stack to stop its endpoint
and discard its identity. Recreating the stack issues new identities, so the old
peer cannot authenticate the replacement. Certificates last one year; renewal
currently requires teardown and re-pairing.

## Simple broadcast interrupt device

The guest sees experimental PCI identity `1234:11f0`, a 4 KiB BAR0 and level
INTx. Registers use aligned 64-bit little-endian accesses.

| Offset | Register | Behavior |
| --- | --- | --- |
| `0x00` | SEND | Writing any value attempts one notification to every authorized peer. Reading returns the number of peers that queued the last broadcast locally. |
| `0x08` | RECEIVE | Reading returns 1 if an interrupt is pending and clears it; otherwise returns 0. Writes are ignored. |

Notifications may coalesce and carry no guest payload or sender identity.
Offline or full peers are skipped independently. A queued notification is not
a delivery acknowledgement. Reset clears local state; queued or in-flight
notifications may reassert the interrupt. See the
[device contract](../devices/simple/README.md) for complete register behavior.

## Testing

Each core queue holds at most 256 messages of up to 10 KiB per peer.

The ordinary Go suite also builds a fixture shared library and exercises every
native ABI callback through a C loader, including independent BAR and instance
state, interrupts, DMA copies and faults, transfer bounds, worker/foreign-instance
rejection, capability revocation,
reset and close with two separately loaded libraries. Core tests cover three authenticated
participants, addressed delivery, sender identity, repeated port names, per-peer
ordering, queue isolation, fair receive and independent disconnects. These tests
run without a hypervisor.

The default core acceptance case [`integration/tests/devices`](../integration/tests/devices)
uses `devices/simple` and a three-port fixture wrapping its model.
`just test-acceptance devices` verifies real guest INTx delivery and acknowledgement, local and TCP pairing, two independent device
pairs attached to one VM, a three-port logical device across a host and two DPU
attachments, per-port identity and BAR size enumeration, independent registers
in all six BARs, interrupts acknowledged through BAR0/BAR1/BAR5, restart and
launch cleanup. CI builds the native frontend for this
KVM-required case. Its test-only
guest probe uses the existing Linux UIO driver; it adds no runtime transport
component to the guest. A separate test-only module allocates kernel DMA buffers
and verifies copies, bus-master permissions, faults, MMIO rejection and the
server port's lack of DMA. See the case's README for local image input and setup.
The TCP case uses independent catalogs on one test host; it does not establish
physical cross-host routing. Multi-peer broadcasting is covered by model tests;
the three-port stack phase also checks both remaining DPU endpoints after the
host disconnects, followed by host reconnection.

The [setup and attachment API](device-interfaces.md) generates manifests from the same declarations used at runtime.

### SR-IOV checkpoint ordering

The frontend freezes enabled VFs before their PF and resumes the PF before its
VFs. Each function retains its own model payload, PCI configuration and MSI-X
state. Restore loads the PF payload before opening frozen VF children with fresh
DMA callbacks. VF `OnAttach` handlers are deferred until resume, including VFs
without event notifiers. Model setup must defer workers to `OnAttach`.

The native migration stream is version 2 and restores captured read-only
SR-IOV capacity before PCI configuration validation. Version 1 streams remain
readable; new streams require the updated frontend. Older device packages
remain runnable, but capturing enabled VFs requires rebuilding with this SDK.
See `integration/stack-freeze-sriov` for the Linux PF/VF acceptance fixture.

## BMC firmware bridge

The embedded device SDK includes `pkg/device/firmware` for persistent modeled
board flash. BMC adapters use the version-1 media protocol on vsock port 4052
for `firmware-state`, `firmware-stage`, and `firmware-activate`. Stage requests
carry a firmware manifest and matching `size_bytes`, followed by the payload;
activation requests carry the staged SHA-256 digest. Successful firmware
responses include a `firmware` snapshot. Payloads are bounded to 512 MiB and
validated by digest and board PSID.

The broker receives and verifies uploads in a private temporary file before
acquiring the target power-control lock, lifecycle claim, or shared flash lock.
A slow upload therefore does not block power control or firmware-state reads.
After reception it rechecks the original binding and board identity and commits
the verified bytes using bounded local file I/O under the locks. An upload is
rejected if its authority or board changed; it is never redirected to a new
target. The temporary file is unlinked immediately and closed on every exit.
Interrupted or invalid reception leaves the active and pending selections intact.
This upload recheck does not synchronize general binding revocation with other
firmware or privilege operations.

The daemon authenticates the BMC by its peer CID and existing power-target
binding. It selects the single BF4 board attached to the target through `dpu`
or `dpu-b`, with a granted filesystem and explicit `firmware_psid`. Missing or
ambiguous authorities are rejected. Requests cannot select host paths or other
machines. The broker and device share the same transaction-locked flash store.

The `require-host-privilege` operation verifies that the bound board explicitly
sets `privilege_mode` to `zero-trust`. It checks configuration; it does not
change privileges. Guest adapters must support these operations to use them.

Firmware may be staged while the bound DPU target runs. Activation requires
that target to be stopped with no remaining runtime or pending boot intent.
The daemon holds the target's lifecycle claim through activation and rejects
an incomplete stop without changing the pending firmware selection. The BMC
does not automatically stop the target. This check applies to the bound DPU
target; it does not require attached host VMs to stop.
