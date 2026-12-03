<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Device setup and attachment

A native device declares its port interfaces with `native.RegisterSetup`.
The same declarations produce the package's interface descriptor when
`vm device package build` runs the device's `main`, and create a fresh model for each
runtime attachment. `Attach()` validates and
freezes the layout, then returns control to the frontend. `RegisterSetup` is the
only registration entry point; device code supplies callbacks through `Setup`.

```go
func init() {
    if err := native.RegisterSetup("doorbell", []string{"left", "right"}, setup); err != nil {
        log.Fatal(err)
    }
}

func setup(s *native.Setup) error {
    var value uint64
    if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
        return err
    }
    if err := s.BAR(4096,
        func(uint64, uint32) uint64 { return value },
        func(_ uint64, v uint64, _ uint32) { value = v }); err != nil {
        return err
    }
    if err := s.INTx(func() bool { return value != 0 }); err != nil {
        return err
    }
    if err := s.OnReset(func() { value = 0 }); err != nil {
        return err
    }
    return s.Attach()
}

func main() {
    if err := native.WriteDescriptor(os.Stdout); err != nil {
        log.Fatal(err)
    }
}
```

## Declarations

| Method | Purpose |
| --- | --- |
| `Port()` | Select behavior for the named attachment. |
| `PCI(identity)` | Declare its PCI identity once. |
| `BAR(size, read, write)` | Add one memory BAR; declaration order determines its index. |
| `BAR64(size, read, write)` | Add a prefetchable 64-bit memory BAR and reserve its upper PCI slot. Later callbacks use physical BAR indices; the existing 4 KiB–1 GiB size bound applies. |
| `BARReadMemory(bar, offset, size)` | Overlay page-aligned register memory for direct guest reads; retain BAR write callbacks. |
| `INTx(level)` | Register the optional interrupt-level callback. |
| `MSIX(vectors, pending)` | Declare up to 64 MSI-X vectors and their notification callback. |
| `MSIXWords(vectors, pending)` | Declare up to 2048 MSI-X vectors with a callback per 64-vector word. |
| `NoInterrupts()` | Declare a PCI function with neither INTx nor MSI-X. |
| `EnableDMA()` | Opt this port into `Host().Memory()` guest-memory access. |
| `UseFilesystem()` | Set the device-level `filesystem: true` manifest declaration. |
| `OnEvent(handler)` | Declare event-driven execution and obtain a worker-safe notifier. |
| `OnReset(reset)` | Register the required reset callback. |
| `OnAttach(start)` | Start runtime work after descriptor validation; skipped during metadata generation. |
| `OnClose(close)` | Release resources and stop/join workers, including after initialization failure. |
| `Attach()` | Validate and seal declarations; return immediately. |

Each port has one to six power-of-two BARs, between 4 KiB and 1 GiB each.
Handlers receive little-endian values and offsets within their BAR. A nil read
returns zero; a nil write ignores writes; at least one handler is required.
Omitting all interrupt declarations retains an INTx interface with its level
permanently deasserted. `NoInterrupts` explicitly removes that interface; it is
mutually exclusive with `INTx` and `MSIX`. PCI identity and BAR geometry must
depend only on the port, not on connectivity or mutable state.
Declarations after `Attach`, duplicate reset/cleanup/start handlers, and returning
without `Attach` are errors. Native C ABI remains version 2.

## Memory-backed BAR reads

Use `BARReadMemory` after declaring its BAR to reserve a zero-initialized,
4 KiB aligned read aperture. Declare aligned registers with
`memory.Register32(offset, initial)` during setup, then call `register.Store(value)`
when device state changes. Values are little-endian BAR values. Guest writes
still reach the original BAR callback with the original BAR offset; they do not
modify the aperture unless the device explicitly stores a new value.

The native frontend uses QEMU ROM-device memory so KVM can service reads without
entering the device. Older frontends and hosts with incompatible page sizes use
the same register contents through read callbacks. Deferred SR-IOV VF models
also retain callback reads; their model handles do not exist during PCI
realization. No stack configuration or
PCI layout change is required. Unmapped parts of the BAR retain ordinary read
callbacks. Keep read-to-clear registers, clocks and other read-side effects
outside these apertures.

Each aligned 32-bit store is atomic for guest 32-bit reads; multiple registers
are not an atomic snapshot. The device owns reset values and must update every
mirrored register when its underlying state changes. Closing the attachment
revokes stores before the frontend frees its RAM. The frontend owns the backing
allocation; C never retains a Go pointer.

## Runtime capabilities and workers

`Host()` supplies DMA and event notifications, `Peers()` supplies authorized
messaging, and `VMD()` supplies logical-device services. Acquire DMA after `EnableDMA`; transfers are
allowed only inside a live frontend callback. Metadata generation provides an
inert DMA capability, empty peers, and no filesystem.

Declare persistent files with `UseFilesystem`. The generated manifest opts in
for the whole logical device if any port declares it. In `OnAttach`, acquire
`VMD().FS()` and start workers that perform file I/O through that capability.
Register `OnClose` first and join those workers there. `OnAttach` must return
promptly; it must not perform blocking file operations itself. See
[device filesystems](device-filesystem.md) for durability and lifetime rules.

A port may declare `UseNetwork()` for one optional managed Ethernet uplink.
During `OnAttach`, obtain `device.NetworkProvider` from `VMD()` and call
`Network(notifier)`. A nil network means the stack did not bind an uplink.
`TryTransmit` copies complete Ethernet frames into a bounded queue and returns
false under backpressure; `TryReceive` transfers ownership of a received frame.
The notifier schedules frontend work for packets, restored capacity, and errors.
Return terminal errors from `Errors()` at the frontend event boundary. Call
`Reset()` when resetting the device to discard queued traffic. The runtime closes
the uplink after device cleanup and joins its workers. Device code never sees a
host interface name, namespace, or file descriptor. No additional PCI function,
guest TAP, or guest packet service is involved.

The runtime checks the complete PCI interface against the packaged descriptor
before calling `OnAttach`. A mismatch or missing required filesystem fails
initialization and runs cleanup. Metadata generation calls setup and cleanup for
each port, but never calls `OnAttach`; cleanup must tolerate workers not started.
No callback may perform unbounded work or block on peers.

`OnAttach` returns synchronous startup errors to the frontend. The device owns
errors from workers started there: propagate them to the worker's reporting
boundary and log terminal failures to stderr as soon as they occur, with the
device name, port, operation, and cause. Then let that worker exit. Do not leave
an error unread in a channel until `OnClose`, or use `log.Fatal`/`os.Exit` from
a worker: the library shares QEMU's process. `OnClose` still stops and joins
workers and returns any unreported cleanup errors; it must not return a worker
failure that has already been logged.

`OnReady` only controls PCI enumeration. If asynchronous initialization fails,
report its cause separately while leaving readiness false. Error reporting
does not itself reset the device, remove its PCI function, or stop the VM.

## Event-driven execution

`OnEvent(handler)` declares `"events": true` in the generated port descriptor
and returns a `device.Notifier`. The handler runs on the owning frontend thread,
where it may use that PCI function's DMA capability and update interrupt state.
Workers call `Notify()` after publishing work into a synchronized queue. Notify
only schedules a deferred callback; it never runs device logic, transfers guest
memory, or injects interrupts on the worker's thread.

Notifications coalesce. Treat them as a request to inspect current state, rather
than one callback per message. Drain a bounded batch and notify again if work
remains. A notification arriving during the handler schedules another callback.
Event-enabled ports have no periodic interrupt timer. Guest BAR accesses still
run their normal handlers and update interrupts immediately.

```go
var notify device.Notifier
var err error
notify, err = s.OnEvent(func() error {
    for range 64 { // Choose a budget appropriate to the device.
        message, ok := s.Peers().TryReceive()
        if !ok {
            return nil
        }
        if err := process(message); err != nil {
            return err
        }
    }
    notify.Notify() // A bounded continuation checks for remaining work.
    return nil
})
if err != nil {
    return err
}
```

Peer arrivals, connection changes, and restored send capacity after `SendFull`
automatically notify event-enabled attachments. An initial notification reconciles
state already present at attachment. When a worker owns peer messages, it can
assert `device.ObservablePeers` and call `Subscribe()` instead of sleeping and
retrying. Each subscription has its own coalesced `Changes()` channel and must be
closed by its owner. Subscriptions carry hints, not copies of messages: PFs, VFs,
and workers must still coordinate who calls `TryReceive`. Runtime peer objects
implement this optional interface; metadata peers have no live notifications.

Register cleanup before starting workers in `OnAttach`, then stop and join them
in `OnClose`. Metadata generation never starts workers or invokes the handler.
Close revokes the notifier before model cleanup, and retained notifiers become
inert. Reset discards stale hints and requests fresh reconciliation after the
model's reset callback. A handler error is rendered once and permanently stops
event dispatch for that attachment; reset does not reactivate it. Recreate the
attachment after correcting the failure.

Each VF receives its own notifier and memory capability. Closing one VF does
not revoke its PF or siblings. Native setup enforces the same event declaration
for PF and VF geometry and binds each handler and notifier to its attachment.

This is an optional native ABI 2 extension: `VMDeviceOpenEvents`,
`VMDeviceHandleEvents`, and, for SR-IOV, `VMDeviceOpenVFEvents`. The frontend must
supply a thread-safe scheduling callback, dispatch on the owning frontend thread,
and close the model before destroying that callback's context. Event-enabled
packages require the updated frontend and SDK. Stack YAML is unchanged, and
existing devices retain their current execution model until they opt in.

## Build workflow

The [simple device](../devices/simple/main.go) demonstrates the API. Build its
package into the local package cache:

```sh
vm device package build ./devices/simple --tag localhost/simple:dev
```

The build runs the package's `main`, whose `native.WriteDescriptor` call writes
the interface declared by setup, then compiles the shared library, which runs
`init` and serves attachments. The interface is recorded only in the package;
nothing is generated into the source tree. Vmctl passes it to QEMU before the
library is loaded, and the runtime rejects a library whose setup declares
anything else. Stack `build` declarations use the same builder. The device is
its own Go module that imports only the SDK packages, `pkg/device` and
`pkg/device/native`, never another device; `vm` compiles it against the SDK
embedded in the `vm` binary. Consumers of OCI packages need no compiler. See [device packages](device-packages.md) for
the recorded package metadata.

## Migrating from direct factories

`native.Register` and `device.Factory` have been removed. Replace the factory
registration with `native.RegisterSetup(name, ports, setup)`. In the setup callback:

- Construct attachment-local model state using `Port()`, `Host()`, `Peers()`, and
  `VMD()` as needed.
- Declare the PCI identity and each BAR, binding model methods to their handlers.
  Register interrupts and optional capabilities through the corresponding setup
  methods; finish with `Attach()`.
- Register reset and cleanup through `OnReset` and `OnClose`. Start workers in
  `OnAttach`; cleanup must also handle metadata generation and failed setup,
  where workers may never have started.
- Call `WriteDescriptor` from the executable's `main`. `vm device package build` and
  stack `build` declarations run it. Keep hardware declarations independent
  of runtime state so generation and attachment produce the same layout.

This is a Go source compatibility break. The native C ABI remains version 2;
stack YAML and device package metadata formats are unchanged. Newly built
libraries require the expected PCI interface in their private launch configuration
and reject mismatches before `OnAttach`. Already compiled libraries contain their
own SDK code and do not acquire this validation merely by updating Vmctl.
Legacy ABI 1 remains unsupported.

## PCI function reset

Native PCIe functions advertise Function Level Reset (FLR). A guest request
through the PCIe Device Control register runs QEMU's PCI reset path and the
attachment's required `OnReset` callback. It does not restart the VM or recreate
the native library. No stack field or additional setup declaration is needed.
Existing device packages acquire this capability when used with the updated
native QEMU runtime; updating only the device package is insufficient.

The frontend drains posted writes, cancels pending interrupt and event callbacks,
clears VPD access registers and MSI-X state, and reopens deferred readiness.
QEMU also resets PCI configuration according to the function type; VF BAR
placement remains controlled by the PF. Guest software
must quiesce the driver and restore/reinitialize the device through the normal
PCI reset lifecycle. Model reset handlers must discard queues, invalidate old
memory-access permissions, and prevent pre-reset work from affecting newly
allocated resources. Persistent device identity remains the model's responsibility.
For SR-IOV, resetting a PF disables its owned VF group and closes those models;
resetting one VF preserves the PF and its sibling VF attachments.

The event SDK requests reconciliation of fresh state after a normal reset.
As documented above, a terminal event-handler error permanently revokes that
attachment's notifier; FLR does not reactivate it. Recreate the attachment after
correcting such a failure.

The native C regression suite links QEMU's actual FLR helpers and checks byte,
word, and dword triggers, the self-clearing request bit, per-function isolation,
and reset callback ordering. Live guest tests must separately verify driver
reinitialization and successful I/O after reset.

## Optional capabilities

### MSI-X

`setup.MSIX(vectorCount, pending)` selects 1–64 MSI-X vectors instead of INTx.
`pending` returns a bit mask and consumes those notifications. It runs after
BAR accesses and after event dispatch while MSI-X is enabled. Setups without
`OnEvent` also sample it once per millisecond of guest virtual time. It must do
bounded work and may use `Host().Memory()` when DMA is declared. The frontend owns masking, the pending-bit array, and delivery.
Notifications for masked vectors are retained until the guest unmasks them;
while MSI-X is disabled the model keeps its notifications. Event-driven ports
check them when the guest enables MSI-X, without requiring another device event.

`setup.MSIXWords(vectorCount, pendingWord)` supports 1–2048 vectors. Its callback
receives a zero-based word index, consumes notifications only for that word,
and returns a 64-bit mask. The frontend polls each declared word; unused bits
in the last word are masked by the SDK.

MSI-X reserves BAR5, so model BARs must fit BAR0 through BAR4. Declaring INTx
and MSI-X together is an error. The existing INTx default is unchanged for
setups that call neither `MSIX` nor `NoInterrupts`.

Generated port metadata contains `"no_intx": true` and `"msix_vectors": N`.
`setup.NoInterrupts()` generates only `"no_intx": true`, without MSI-X vectors,
for devices without interrupts.
The optional `VMDeviceMSIXPending` symbol extends native ABI 2 and is required
only when MSI-X is declared. Devices with more than 64 vectors additionally
require `VMDeviceMSIXPendingWord`; existing compiled devices with at most 64
vectors remain compatible with the updated frontend. Packages and frontends using this feature must be
rebuilt with this SDK. Reset clears the frontend table and pending bits; model
reset handlers must also clear their pending notifications.

The optional ABI 2 symbols `VMDeviceReadMSIX` and `VMDeviceWriteMSIX` combine
a BAR access with pending-word collection under one PF-family callback lock.
The caller supplies storage for at most 32 words and retains ownership of
interrupt delivery. The experimental frontend setting `VM_NATIVE_FUSED_MSIX=1`
uses them only with MSI-X enabled, normal locked I/O, and immediate interrupt
delivery. Missing symbols retain the separate callbacks. This setting changes
neither guest registers nor MSI-X masking and requires a package rebuilt with
the updated installed `vm` SDK.

For the current mlx5 SF BAR layout, `VM_NATIVE_MLX5_COALESCE_EQ=1` is an
experimental KVM posted-write option. It registers only the 12-byte EQ
consumer-doorbell range at offset `0x2040` in each of the 64 one-MiB SF
windows in BAR 2. It requires normal locked I/O, vendor `0x15b3`, and a 64-MiB
BAR 2. It does not post command, SQ, or CQ doorbells. The frontend drains posted
writes before packet callbacks enter the device reentrancy guard, and before
reset or close. This option is specific to that device layout, defaults off,
and requires live guest validation; it is not a generic ABI guarantee.

`VM_NATIVE_MLX5_COALESCE_UAR=1` extends that experiment to packet queue
doorbells: UAR space after the first two pages of a one-MiB PF BAR 0 and each
SF window of BAR 2. Firmware mailboxes stay synchronous, and VFs are excluded.
This mode adds a one-millisecond virtual-clock flush timer per participating
PF, because a posted first-packet SQ kick might otherwise have no subsequent
access to drain it. The timer drains writes; it does not poll the Go model for
interrupts. Actual dispatch latency also depends on host scheduling. This
option defaults off and needs separate latency and throughput validation.

Frontend contributors can run `python3 internal/clients/qemu/native/check.py
/path/to/qemu-10.2.4` after the native build script configures that release tree.
These C tests execute the frontend functions with stubbed QEMU services, without
launching a VM. They cover interrupt selection, notification bounds, disabled
MSI-X, reset, and restoration of the DMA callback owner. They do not replace
live guest delivery tests.

### PCI vendor capability

`setup.PCIVendorCapability(size, read, write)` adds one conventional PCI vendor
capability of 4–32 bytes, including its three-byte header. Size must be a
multiple of four. Reads are required; a nil write handler makes the payload
read-only. Handlers receive aligned 1-, 2-, or 4-byte little-endian accesses
with offsets relative to the capability, on the frontend dispatch thread.
They must not block and may use declared DMA, as BAR handlers do.

QEMU allocates the capability offset and owns the ID, linked-list pointer and
length at bytes 0–2. It overlays those header bytes on reads and never passes
them to the write handler. A write overlapping the header can still update
payload byte 3. Payload accesses after close, beyond the declaration, or with
unsupported width or alignment do not reach setup handlers. Reset must clear
any model-owned payload state that should not survive a device reset.

Generated port metadata contains `"pci_vendor_bytes": size`. The optional
`VMDeviceReadPCIVendor` and `VMDeviceWritePCIVendor` symbols extend ABI 2; the
frontend loads them only when this capability is declared. Rebuild packages
and frontends using this feature with the current SDK.

After configuring QEMU 10.2.4 with the native build script, run
`python3 internal/clients/qemu/native/check.py /path/to/qemu-10.2.4` for frontend
unit tests. They execute the actual config-space callbacks with stubbed QEMU
services, covering header preservation, partial header writes, bounds, close,
and restoration of the DMA callback owner. Live PCI enumeration is a separate
acceptance check.

### Read-only PCI Vital Product Data

`setup.PCIVPD(size, read)` declares 4 bytes to 32 KiB of VPD in whole
dwords. `read func(offset uint32) uint32` returns a little-endian dword at
an aligned offset into the data. The model owns the VPD records, end tag,
checksums, and identity. Prepare an in-memory snapshot before `OnReady`
succeeds if identity is loaded through VMD or received from a peer. Reads run
on the frontend thread and must not block, perform file I/O, or use DMA.

The frontend allocates the standard VPD capability and owns its address,
data, and completion registers. Linux exposes the contents through
`/sys/bus/pci/devices/<BDF>/vpd`. Reads complete synchronously; out-of-range
reads return all ones without calling the model. Writes complete without
changing the read-only data. Reset clears the access registers; the model
controls the lifetime of its identity. Each attachment has independent access
registers, even when several attachments report the same logical identity.
VPD is declared on PFs; VFs do not inherit it.

Generated port metadata contains `"pci_vpd_bytes": size`. The optional
`VMDeviceReadPCIVPD` symbol extends ABI 2 and is loaded only when VPD is declared.
Packages using VPD require a frontend and SDK that support it; older metadata readers reject
the unknown declaration. Device packages without VPD retain their existing
interface. Stack YAML and core storage are unaffected.

### SR-IOV and readiness

`setup.SRIOV(total, deviceID, setupVF)` reserves 1–255 VFs on the PF's dedicated
PCI bus. This implementation requires DMA and MSI-X. The callback creates each
VF only when the guest enables it, using a zero-based index and that VF's own
`Host().Memory()`.
Each VF must declare the PF's BAR sizes, MSI-X count, vendor, class and revision,
with the declared VF device ID. The current frontend exposes vendor capabilities
only on the PF; VFs do not inherit them. Nested SR-IOV and VF deferred readiness
are not supported. VF workers start through `OnAttach` after geometry validation.

If a VF's declarations differ from its expected interface, the error identifies
the port, zero-based VF index, and first mismatched field, for example:

```text
device virtual function does not match its declared hardware geometry
  port: host
  VF index: 0
  expected BAR0 size: 4096 bytes
  actual BAR0 size: 8192 bytes
  hint: update the VF setup to use the expected value
```

The failed VF is closed before any of its `OnAttach` workers start.

VFs borrow the PF's peers and VMD services. Their models must coordinate shared
peer-queue consumption. Declare filesystem requirements on the PF; retained
filesystem views are scoped to the PF's lifetime. Closing a VF joins its workers
and revokes its DMA, without disconnecting siblings. The frontend closes all VFs
before PF reset or close. A failed VF setup disables any partially created group.
`NumVFs` cannot change while VFs are enabled.

`setup.OnReady(poll)` delays enumeration with PCI Configuration Request Retry
Status while workers initialize state. `setup.VFCapacity(count)` optionally
narrows the maximum reserved by `SRIOV`. Both callbacks are nonblocking and may
not use DMA. Readiness becomes latched on the first true result; capacity is
sampled at that point, clamped to the reservation, and can be zero. Neither can
change an enumerated device until reset. Reset handlers must clear readiness
before starting another asynchronous initialization, if needed.

If VF capacity comes from an asynchronous firmware query, keep `OnReady` false
until the query succeeds and retain that configuration for `VFCapacity`. An
unavailable query must not be reported as a successful zero-VF configuration,
because that count remains latched until reset. When configuration is supplied
by shared device parameters, resolve those parameters and any persisted identity
locally instead. The mlx5 device uses this model so its PCI readiness does not
depend on firmware-server availability.

Generated port metadata carries `deferred_ready` and an `sriov` object with
`total_vfs`, `device_id`, and optional `dynamic`. Setup binds each declaration
to its callback and validates the resulting interface before runtime work starts.
The optional ABI 2 extensions are `VMDeviceOpenVF`, `VMDeviceReady`, and
`VMDeviceVFCapacity`; VFs use the existing BAR, MSI-X, reset and close callbacks.
Rebuild packages and frontends using these features with the current SDK.

## USB native ports

A package can declare a USB-only port by calling `Setup.USBEndpoint()` and
then `Setup.Attach()`. For a port with a default PCI function, call
`Setup.USBEndpointWhen("select_usb")` alongside the normal PCI declarations.
Use the same declaration during discovery and runtime. The package chooses
the parameter name. An omitted selector or a value of `"false"` selects PCI.
A value of `"true"` selects USB. Omit `pci_address` on a USB attachment.

The USB library exports two functions using the host C ABI:

```c
uint64_t VMDeviceOpenUSB1(char *config, char *socket, char *error, uint32_t capacity);
void VMDeviceCloseUSB1(uint64_t handle);
```

Open consumes the launch configuration synchronously, connects to the supplied
Unix socket as a usbredir peripheral, starts its worker, and returns a nonzero
handle. On failure, release partial resources, write a bounded error message
and return zero. A Go package can use `native.OpenUSBServices` to open the
attachment's peer and VM services. Close stops and joins the worker and
releases those services. No DPU or peer VM needs to be running for enumeration.

On q35 and virt, vmctl provisions one xHCI controller per four peripherals.
The controller occupies a PCI slot. Each peripheral attaches to its USB bus.
The usbredir implementation must support xHCI negotiation, including 64-bit
packet IDs, 32-bit bulk lengths and endpoint maximum packet sizes.

## I²C targets

A custom device declares its bus and 7-bit address in its registered port setup:
`s.I2CTarget(2, 0x50, handler)`, followed by `s.Attach()`. The package descriptor
records `"i2c": {"bus": 2, "address": 80}` on that port. Instance parameters
may change the data served by the handler, but the declared placement must
match the descriptor generated during the build.

The machine selects this port using the ordinary binding:

```yaml
devices:
  inventory:
    source: board-fru
    port: eeprom
```

The initial backend exposes the BlueField-3 BMC profile's AST2600 buses 0–15.
Planning rejects unsupported boards, duplicate targets, addresses occupied by
onboard peripherals, and PCI addresses on I²C bindings. Valid target addresses
are 0x08–0x77. The onboard EEPROM at bus 7/address 0x50 and sensor at
bus 8/address 0x4d are reserved and cannot be replaced by package targets.
To use the same model at multiple addresses, declare a separate port for each
placement or build separate packages. Targets can optionally return a controller
write through `device.I2CResponder`, as described below. Alert signaling is
unsupported.

Implement `device.I2CHandler` with synchronous, nonblocking callbacks. They run
on QEMU's guest thread, so a slow handler stalls BMC execution. Avoid blocking
I/O or waiting for workers in these callbacks:

| Callback | Meaning |
| --- | --- |
| `Start(read bool) bool` | START or repeated START. True acknowledges the address. |
| `Write(value byte) bool` | Controller writes one byte. True acknowledges it. |
| `Read() byte` | Return the next byte to the controller. |
| `NACK()` | Controller NACKed a received byte. |
| `Stop()` | Transfer finished. |

For a register read, a controller can start a write, send an offset, and
issue a repeated START for reading. Preserve the device's register pointer
across those two starts. Each attachment gets a separate model and a matching
close callback when registered. Register an `OnReset` handler to restore the
register pointer and other volatile model state when the guest resets.
I²C target checkpointing is unsupported.

An IPMB-style target can also implement `device.I2CResponder`. After
`Stop`, the runtime calls `I2CReply` when no earlier reply is pending. Return
the requester's seven-bit address and up to 255 payload bytes to initiate a
separate write on the same bus. An empty payload completes the request without
a return write. The receiving controller must support asynchronous target writes.

Each attachment can have one reply queued or in flight. A STOP received during
that time still calls `Stop`, but does not call `I2CReply` or queue another
reply. Replies with destination 0, the target's own address, an address above
0x7f, or more than 255 payload bytes are discarded without sending. If the
receiving controller NACKs the address, the reply is discarded; the runtime
does not retry it.
Reset and close cancel queued or in-flight replies. These cases do not report
delivery failure to the model, so requester timeouts and retries must handle
missing replies.
