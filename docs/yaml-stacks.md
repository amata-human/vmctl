<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# YAML stacks

`vm stack` is a finite, host-local orchestration layer over the same image,
network, volume, and machine state used by the imperative commands. A stack is one
declarative slice of a lab. Its last accepted `stack up` manifest location and
teardown order are registered in the selected state directory. Like other
stateful commands, it executes through the per-user runtime daemon. A strict
YAML file describes builds, flat L2 networks, persistent block volumes, and
VMs with ordered network and volume attachments.

A cross-host lab applies its intended stack independently on each host and
pairs selected managed networks afterward. Stack YAML contains no host
placement or pairing metadata, and Vmctl does not synchronize the files. See the
[lab model](lab-model.md) and [cross-host network guide](cross-node-networks.md).

This guide explains lifecycle and operator workflows. The normative field
reference is the [stack file specification](stack-file-specification.md).
Native device stacks declare version 0.5, 0.6, or 0.7 at the document root.
Format 0.6 supports an explicit empty NIC list; format 0.7 adds VM image
publishing and deployment without VM build sources. Existing formats 0.1–0.6
and unversioned legacy 0.1 files remain accepted throughout the 1.x
release line, and `vm stack config` emits the effective explicit quoted marker.

```sh
vm stack validate -f path/to/vm.yaml
vm stack config -f path/to/vm.yaml
vm stack build -f path/to/vm.yaml
vm stack up -f path/to/vm.yaml
vm stack list
vm stack inspect <stack-name>
vm stack identity <stack-name> [--path | --public]
vm stack ps -f path/to/vm.yaml
vm stack ps --check -f path/to/vm.yaml
vm stack stop -f path/to/vm.yaml
vm stack down -f path/to/vm.yaml
vm stack down --volumes -f path/to/vm.yaml
vm stack down <stack-name>
vm stack rm <stack-name>
vm volume ls
vm volume inspect <volume>
vm volume rm <volume>
```

`vm stack identity` prints the guest SSH identity of a known stack for scripts
that reach its machines without `vm shell`: the private key path and the
OpenSSH public key, or only one of them with `--path` or `--public`. Each stack
has its own key in the state database; the command materializes the
owner-only client cache under `ssh/keys/<id>/identity` when it is missing and
prints its path, never the key material. A script can then connect with
`ssh -i "$(vm stack identity lab --path)" ...`, or authorize the stack key on a
guest OS installed outside `vm` with `vm stack identity lab --public`.

`-f` defaults to `vm.yaml`. Relative build directories resolve from the
directory containing that file, independent of the caller's current directory.
Each image build directory must contain `Image.pkr.hcl` when building. In
format 0.7, deploying a published image does not require that directory. Native
device build directories contain the device's Go main package; see
[native devices](native-devices.md). Unknown fields, duplicate YAML keys,
aliases/anchors, invalid references, and dependency cycles are rejected before mutation. VM startup is
topologically ordered by `depends_on`, with alphabetical ordering among ready
peers.

A native device attachment can request an exact guest PCI address:

```yaml
vms:
  dpu:
    image: library/ubuntu-26.04-amd64:latest
    devices:
      nic-client:
        source: nic
        port: client
        pci_address: "0000:03:00.0"
```

Here `nic` names a top-level device declaration in a format 0.5 stack.
Omit `pci_address` to use automatic placement. Explicit addresses and retained
positions are reserved before new automatic assignments. Addresses use domain
zero, buses `00` through `ff`, slots `00` through `1f`, and functions `0` through
`7`; chipset and topology reservations still apply. See the
[placement rules](stack-file-specification.md) for topology constraints.
Changing a retained attachment's explicit address requires machine recreation.

`stack up` records the stack name, absolute manifest path, manifest content
digest, and dependency order before it begins resource effects. Reapplying the
same stack from a moved manifest updates that registration. `stack list` shows
all registered stacks, their manifest paths, owned resource counts, and one of
`current`, `changed`, `missing`, or `unavailable` for the recorded source.
Missing or unreadable sources also emit a warning with the recorded path while
the catalog continues listing the remaining stacks.
Resources created by older `vm` versions are also discovered from their stack
ownership markers and shown as `unregistered`. `stack inspect <stack-name>`
shows the same source status together with the owned machine, network, and
volume names.

In formats 0.2 through 0.6, each VM names an existing image tag or owns an
inline image build. An inline build requires a path containing
`Image.pkr.hcl`; its optional tag defaults to `<stack-name>/<VM-key>`. A VM may
also set `arch`, `smbios`, `accelerator`, `machine_type`, `cpu_model`, `nic_model`, `firmware`, `netboot`,
`cpus`, `memory_mib`, `nics`, `volumes`, `allow_egress`, `env`,
`wait_ready`, `ready_timeout`, `probes`, `depends_on`, and `power_target`.
`vm stack build` explicitly builds each unique inline image. Plain `stack up`
does not invoke Packer; it reports every missing image without creating stack
resources. `stack up --build` explicitly builds inline images first. Both
build paths reuse a current image whose core build-input hash matches; add
`--no-cache` to force the explicitly requested builds. Format
0.1 retains its legacy top-level `images` declarations and implicit missing
image builds. Explicit stack values override image defaults.

## Publish a stack and deploy without VM build sources

Use format 0.7 and give each build output its full registry reference:

```yaml
version: "0.7"
name: demo
vms:
  controller:
    arch: arm64
    image:
      tag: registry.example.com/team/controller:v1-arm64
      build:
        path: ./images/controller
```

On the producer, prepare the host and recipe's local parent images, authenticate
with `vm image login registry.example.com`, then build and publish:

```sh
vm stack build -f vm.yaml
vm stack push -f vm.yaml
```

On a prepared receiving host, copy the same `vm.yaml` and any runtime assets.
The VM build directory and Packer are not used for this deployment:

```sh
vm stack up -f vm.yaml
vm stack down -f vm.yaml
```

`up` reuses local images and pulls missing registry-backed images before creating
runtime resources. It does not build VM images implicitly. Registry credentials
must be available on the receiver when required. Runtime assets, including
native device build sources, still have their existing requirements.

To prefetch remote VM images, device packages, and guest firmware packages,
then deploy without automatic VM image pulls:

```sh
vm stack pull -f vm.yaml
vm stack up -f vm.yaml --pull never
```

Push and pull accept VM keys, for example `vm stack push -f vm.yaml controller`.
Shared references transfer once. Push skips VMs without a declared image build;
pull skips local-only references. Every push build output must have an explicit
registry-qualified tag. Use `--replace` with push or pull to advance a changed
tag; existing VMs retain their pinned images and disks. A later `up` reports
image drift and requires recreation. Use `up --build` only when intentionally
building from sources. Formats 0.1–0.6 keep their previous contracts; only 0.7
supports these stack publishing commands and automatic VM-image pulls.

## VM resources and lifecycle

Format 0.4 adds persistent named raw block volumes. The top-level declaration
sets a required positive IEC size, and a VM attaches it by local source name:

```yaml
version: "0.4"
name: database-lab

volumes:
  data:
    size: 40GiB

vms:
  database:
    image: lab/database
    volumes:
      - source: data
        read_only: false
```

The volume is a sparse, unpartitioned, unformatted block image. `vm` exposes
it to exactly one guest as a virtio block device and never owns its filesystem:
partitioning, formatting, checking, and mounting remain guest policy. The
device has a stable `/dev/disk/by-id/virtio-...` identity derived from the
volume UUID. `read_only` defaults to `false`; both read-only and writable
attachments are exclusive to one managed machine in this initial contract.

The volume survives machine recreation and ordinary `stack down`. Use
`stack down --volumes` or `stack rm --volumes` only when the stack-owned data
should also be deleted. `vm volume ls` includes the exact absolute raw-file
path and attachment state, while `vm volume inspect` provides the full record.
That file may be attached to host block tooling only while the volume is
detached. Host mounts are outside `vm` lifecycle ownership, so the operator
must also unmount and detach any loop device before starting a guest that uses
the volume. `vm volume rm` refuses deletion while a managed machine references
the volume.

`arch` accepts `host`, `x86_64`, or `aarch64` (plus the `x86`/`amd64` and
`aarch`/`arm64` aliases). Omitting it selects the host ISA. The selected ISA
must match the image architecture. Selecting the non-native ISA runs the guest
through QEMU software emulation; selecting the native ISA uses KVM when
available and otherwise falls back to software emulation. For a heterogeneous
lab, apply each architecture-specific stack on its matching host and pair the
networks that should remain one guest-visible L2.

```yaml
vms:
  bmc:
    image: demo/bmc-arm
    arch: aarch64
    accelerator: tcg
```

`accelerator` accepts `auto`, `kvm`, or `tcg` in every accepted stack format;
omitting it defaults to `auto`. `auto` preserves automatic KVM selection and
TCG fallback, `kvm` requires usable KVM, and `tcg` forces software emulation.
Changing the policy of a running or frozen stack VM uses the same restart
confirmation flow as other stack changes that must recycle a guest.

In formats `0.5`, `0.6`, and `0.7`, `firmware: {image: registry.example.com/team/uefi:1.0.0}`
selects a verified OCI boot firmware package for the guest architecture. Each
VM pins its package digest; a new reference requires VM recreation. See
[firmware packages](firmware-packages.md) for publishing and cache behavior.

A string `firmware` value selects the QEMU firmware file for a stack VM. Relative paths are
resolved from the directory containing the stack file. For example, a host
with Ubuntu's OVMF package can request UEFI firmware explicitly:

```yaml
vms:
  node:
    image: demo/node
    firmware: /usr/share/OVMF/OVMF.fd
```

`boot_order: [{source: network}, {source: disk}]` sets a persistent network-first
default. Reversing the entries enables disk-first boot with network fallback.
Each object currently accepts only a required `source` field.
BMC boot selections override the default; a consumed one-time selection returns
to the default on subsequent boots. Omission preserves the existing policy.
Changing or removing the order saves the default for the next VM launch without
recreating or restarting the guest. The current process keeps its boot indexes. See
[default boot order](stack-file-specification.md#default-boot-order) for precedence
and a complete example. The order does not itself retry failed network boots.

`netboot.protocols` selects which network boot protocols an EDK2 (OVMF or
AAVMF) guest's firmware enables. It is a set, not an order: EDK2 creates the PXE
and HTTP boot options on the same NIC and orders them itself. `[http]` limits
network boot to UEFI HTTP boot. Vmctl passes EDK2's
`opt/org.tianocore/IPv4PXESupport` and `IPv6PXESupport` `fw_cfg` settings as
`no`, so the firmware does not first try PXE over IPv4 and then IPv6 before HTTP
boot. That models hardware whose firmware network-boots over HTTP only, such as
a BlueField DPU, and keeps a provisioning system's one-time network boot from
expiring while the guest waits out PXE. `[http]` requires `firmware`. Omitting
`netboot`, or `[pxe, http]`, keeps the firmware's default PXE and HTTP boot.
`[pxe]` alone is rejected because EDK2 has no runtime setting that disables
UEFI HTTP boot.

```yaml
vms:
  dpu:
    image: demo/dpu
    arch: aarch64
    firmware: /opt/qemu-efi-aarch64/QEMU_EFI.fd
    netboot:
      protocols: [http]
```

`nic_model` selects the QEMU NIC device model and may include device properties.
For example, an OVMF guest can load an installed UEFI iPXE option ROM with
`nic_model: virtio-net-pci,romfile=/usr/lib/ipxe/qemu/efi-virtio.rom`.

The optional `smbios` mapping accepts `manufacturer`, `product`, and `serial`;
when present, it must set at least one of them. These values set the QEMU system
and baseboard information exposed to the guest. Mirroring the values
into both SMBIOS records lets software identify a modeled platform through
either the DMI system or baseboard fields. For example, manufacturer `Nvidia`
and product `BlueField-3 DPU` let NICo's DPU-agent hardware inventory classify
the guest as a DPU, while the serial participates in its stable machine
identity. Commas and newlines are rejected because QEMU uses commas to separate
SMBIOS option fields.

```yaml
vms:
  dpu:
    image: demo/dpu
    smbios:
      manufacturer: Nvidia
      product: BlueField-3 DPU
      serial: MT020000010003
```

The selected SMBIOS manufacturer, product, serial, firmware, netboot protocols, and NIC
model are immutable machine configuration. Changing any requires tearing down and
recreating the stack VM.
`nics` is an ordered sequence whose entries require `network` and may set
optional `ip` and `mac` values:

```yaml
version: "0.2"
vms:
  node:
    image:
      build:
        path: ./node
    nics:
      - network: admin
        ip: 10.80.0.11/24
        mac: "02:00:00:80:00:11"
      - network: dataplane
        ip: 10.81.0.11/24
```

Images without a local build use the scalar catalog tag directly. `stack build`
accepts either an image tag or a VM key to select a subset of inline
builds. Multiple VMs share an inline build only by declaring the same explicit
tag and identical build path and arguments. Recipe parents remain explicit in
`Image.pkr.hcl` through `local.vm_from` and must already exist locally.

The sequence order determines initial NIC allocation. Reordering retained NICs
preserves their saved hardware positions. Omitted MACs are derived from the
machine and network UUIDs and remain stable across restarts. Explicit MACs are
normalized and become part of the immutable stack definition. A VM cannot
attach the same network twice or repeat a MAC. Omitting `nics` attaches the VM
to the network named `default`. In formats 0.6 and 0.7, `nics: []` requests zero ordinary
managed NICs; omitted or null values still select `default`. In formats 0.1–0.5,
an empty list also selects `default`. For an isolated or native-NIC-only guest:

```yaml
version: "0.6"
vms:
  node:
    image: demo/node
    nics: []
    allow_egress: false
```

Native device bindings remain independent; `allow_egress: true` adds its own NIC.
Changing to zero NICs uses the existing removal/restart workflow.
There is no configured NIC-count maximum; remove the retired `max_nic_slots`
field from existing stacks. Imperative attach and detach reject stack-owned
machines. Repeating `stack up` reconciles NIC membership while preserving
retained identities and hardware positions. NIC entries can be reordered or
inserted anywhere in YAML; additions use the first free position. Removing a
NIC recycles a running guest once. Changing an existing entry's network, `mac`
or `ip` remains immutable drift.

`env` is a strict map of runtime configuration values. A value may be a literal
or an explicit process-environment reference:

```yaml
env:
  LAB_MODE:
    value: test
  DEPLOY_TOKEN:
    valueFrom:
      env: NICO_E2E_DEPLOY_TOKEN
```

Scalar environment entries are rejected; every entry uses `value` or
`valueFrom`. `stack validate` and `stack config` never resolve
`valueFrom.env`. `stack up` resolves all references before builds or state
mutation; a missing variable fails the operation. Resolved values become a
root-only `/etc/vm/environment` file through a generated NoCloud seed and are
immutable for the lifetime of the stack machine. Both literal and resolved
values are plaintext machine configuration, not protected secrets. See
[guest-environment.md](guest-environment.md) for the image hook, validation,
lifecycle, and security contract.

`probes` uses the structured override model documented in
[health-probes.md](health-probes.md); an SSH readiness probe may set `reboots` to require a
specific number of availability transitions before dependent VMs start.

`power_target` authorizes a BMC VM to control the power state and one-shot boot
device of exactly one other VM in the same stack through `vm daemon`'s
host-vsock BMC listener:

```yaml
vms:
  host:
    image: demo/host
  host-bmc:
    image: demo/bmc
    power_target: host
```

The local key is resolved to immutable BMC and target machine UUIDs. It is also
an implicit startup dependency: the target is created first, the binding is
saved, and only then is the BMC started. A BMC cannot target itself, unknown
keys are rejected, and only one BMC may own a given target. Removing either
machine removes the binding rather than retargeting a later machine with the
same name.
Networks declared under `networks` are owned by the stack by default and accept
an optional `mtu` and `options` mapping. To forward LLDP between guests, or
through a managed link, use:

```yaml
networks:
  fabric:
    options:
      forward-lldp: true
```

`forward-lldp` is a boolean that defaults to `false` in every supported stack
format. Options are rejected on `external: true` references, which inherit the
existing network's settings. Changing an owned network's effective options
requires `stack down` before recreation. Existing stack files need no changes.

Format 0.3 can connect an owned network to one existing L2
interface in the current network namespace:

```yaml
version: "0.3"
networks:
  bmc-admin:
    mtu: 1500
    link:
      interface: admin-uplink
```

The target must be an up, unnumbered Ethernet interface at the network MTU.
`stack up` preflights every target, creates missing networks, converges all
links, and only then creates or starts a VM. A repeated unchanged apply repairs
missing VM-owned runtime while retaining link identity. Adding, changing, or
removing link intent after the network exists requires `stack down`; an
imperative or foreign-stack link is never adopted. `stack down` removes the
owned link before its network and never removes or reconfigures the external
interface.

A NIC may instead name an existing managed network directly,
without declaring it in the stack:

```yaml
vms:
  node:
    image: demo/node
    nics:
      - network: lab
```

`stack validate` accepts this state-independent reference. Before changing
stack resources, `stack up` verifies that `lab` exists. With formats 0.2 through 0.6
`--build`, explicit image construction occurs before network resolution; plain
`stack up` performs neither a build nor stack mutation when an image is
missing. The stack may attach its machines to the network but does not create,
configure, or delete it. The explicit external form remains available when the
stack needs a local alias for a differently named existing network:

```yaml
networks:
  fabric:
    external: true
    name: lab
vms:
  node:
    image: demo/node
    nics:
      - network: fabric
```

Formats 0.2 through 0.6 `stack up` verify images, create missing owned networks, and
create or start machines. Repeating an unchanged `up` does not rebuild or replace
resources. A conflicting resource or a changed immutable definition fails
with instructions to run `down`; convergence never silently replaces a disk.
In every accepted stack format, changing a VM's effective `cpus` or
`memory_mib` value preserves its identity, disk, and other configuration. A
stopped VM saves the new resources before it starts. A running or frozen VM is
stopped, updated, and restarted once; live CPU and memory hotplug are not
performed. When resource, device image, or network
reconciliation requires one or more running guests to restart, interactive
`stack up` prompts once before network or machine mutation.
Non-interactive use requires `stack up --force`, which skips confirmation and
force-stops the affected guests before restarting them. Appended NICs hot-plug
without a restart when the saved runtime supports live attachment.
In formats 0.5 through 0.7, changing a device's `image` reference applies a compatible package
update while preserving device identity, bindings, persistent device files,
and VM disks. All affected guests stop before shared device packages switch;
starts follow dependency order. Unchanged references remain pinned even if
registry tags move. See [device packages](device-packages.md#use-an-image-in-a-stack)
for compatibility requirements and retry behavior.

`stack down -f <path>` stops and deletes only stack-owned machines and networks
declared by the selected file. Persistent volumes are retained unless
`--volumes` is explicit. A resource carrying the same stack ownership marker
but absent from the file is retained as an orphan and reported after successful
teardown. Pass `--remove-orphans` to include omitted machines and networks.

`stack down <stack-name>` destroys every resource carrying that stack's
ownership marker and uses the saved dependency order; it does not read the
recorded manifest, so a moved, changed, or deleted file cannot block teardown.
`stack rm <stack-name>` is the equivalent removal spelling. Both commands also
work for unregistered stacks discovered from legacy resource state. The stack
registration is retained after a partial failure and removed only after the
complete teardown succeeds. External and merely referenced networks are always
retained, images are retained, and volumes are retained unless `--volumes` is
explicit. `--force` controls immediate VM termination.
Imperative lifecycle and shell commands work on stack VMs, while imperative
destruction of owned machines, networks, or links remains rejected and points
to the stack-scoped removal command.

Plain `stack ps` reads runtime and cached state without contacting guests.
`stack ps --check` performs a one-shot health check for each running,
stack-owned machine with a registered health probe. It reports `unknown` for a
running machine without a health probe and the runtime state for a machine that
is not running. At most eight probes run concurrently, results are printed in
machine-name order, and `--timeout` (default `2m`) bounds the whole sweep.
`--check --quiet` emits one tab-separated `name health` record for every owned
machine. The command exits zero only when all report `healthy`; observations
are diagnostic and do not cause `stack up` to restart or replace machines.

The checked-in [simple PXE stack](../examples/simple-pxe/vm.yaml),
[network-pairing stack](../examples/stack-pairing/vm.yaml), and
[stack-owned network-link example](../examples/stack-network-link/vm.yaml),
[persistent volume example](../examples/stack-volume/vm.yaml) are executable examples.
The BMC/Redfish, DPF, and NICo labs live in the
[vmctl-examples repository](https://github.com/NVIDIA-dev/vmctl-examples).
There is no special point-to-point network type; examples compose ordinary L2
networks, guests, explicit environment values, and optional `power_target`
bindings. Guest environment values are plaintext rather than protected secrets.
Changed immutable machine definitions require an explicit stack teardown and
recreation. Bind mounts and source-spanned diagnostic work remain separately
scoped in project issues.

## Machine type and nested ARM virtualization

`vms.<name>.machine_type` is an optional string passed as QEMU's machine
selection, including comma-separated machine properties. Omit it (or use an
empty string) to keep the existing architecture-specific default; existing
stacks need no migration. Non-string values are rejected. Select a machine
supported by the guest architecture and installed QEMU. Changing this field
uses the stack restart path: stop the guest, save the new machine type, and
start it again while preserving its identity and disks. A running guest requires
the usual restart confirmation (or `vm stack up --force`). An in-guest reboot
alone does not apply the new QEMU machine settings. Accelerator selection remains governed by
`accelerator`; do not specify a conflicting `accel` property.

For an ARM64 host exposing EL2 for nested KVM:

```yaml
vms:
  worker:
    image: library/ubuntu-arm64:latest
    arch: aarch64
    accelerator: kvm
    machine_type: virt,virtualization=on
    cpu_model: host,sve=off
    firmware: /opt/qemu-efi-aarch64/QEMU_EFI.fd
    cpus: 8
    memory_mib: 32768
```

This requires compatible host hardware and a kernel configured for nested KVM,
QEMU 10.1 or newer, and EL2-capable firmware. The Station lab uses
`kvm-arm.mode=nested` and edk2 2025.11; its kernel needs `sve=off` to avoid an
unsupported EL2 register access during guest boot. Verify KVM availability
inside the guest before provisioning nested workloads.

## HugeTLB-backed guest RAM

Set `vms.<name>.hugetlb_backed: true` to use a Linux HugeTLB-backed QEMU
memory backend with full memory preallocation before boot. The default is
`false`; omitted and explicitly false settings retain ordinary RAM backing.
Existing stack files need no changes. Values must be YAML booleans.

```yaml
vms:
  worker:
    image: library/ubuntu-arm64:latest
    arch: aarch64
    machine_type: virt,virtualization=off
    accelerator: kvm
    memory_mib: 327680
    hugetlb_backed: true
```

The host administrator must provision enough free HugeTLB pages of the host's
**default hugepage size** (shown by `Hugepagesize` in `/proc/meminfo`) on the
NUMA nodes allowed for the VM daemon. For example, 320GiB requires 163,840
2MiB pages. The VM memory size must be a multiple of that page size. The daemon
must have permission to allocate HugeTLB memory, such as membership in the group
selected by `vm.hugetlb_shm_group`. Vmctl does not resize the host pool or change
host permissions automatically. Startup fails if allocation is unavailable;
there is no fallback to ordinary pages.

Changing this setting uses `vm stack up`'s restart flow and preserves the machine
and its disks. An in-guest reboot alone does not apply it. HugeTLB backing is
independent of nested virtualization and guest transparent hugepages. Host KSM
cannot deduplicate this RAM, and unused reserved pool capacity is unavailable to
ordinary host allocations. Do not combine this flag with an explicit
`memory-backend` property in `machine_type`.

## Memory merging (KSM)

QEMU marks guest RAM as mergeable by default, so a host that runs Kernel
Samepage Merging (KSM) scans the guest's pages and shares identical ones. Set
`vms.<name>.memory_merge: false` to exclude one VM; vmctl then starts it with
`mem-merge=off` in the QEMU machine options. The default is `true`; omitted and
explicitly true settings keep QEMU's default and add nothing to the command
line. Existing stack files need no changes. Values must be YAML booleans.

```yaml
vms:
  worker:
    image: library/ubuntu-arm64:latest
    arch: aarch64
    accelerator: kvm
    machine_type: virt,virtualization=on
    memory_mib: 32768
    memory_merge: false
```

The setting is per VM, so other guests on the same host keep the memory saving.
A guest that runs its own virtual machines is the usual candidate: on an arm64
host with nested virtualization, every page that KSM merges in such a guest
invalidates the guest's nested stage-2 mappings in KVM, which can slow the KSM
scanner for the whole host to a crawl. The setting does not start, stop, or
tune KSM on the host, and it has no effect when the host does not run KSM.

`memory_merge` is the only owner of this option when it is present. A stack
file that sets it, to either value, together with a `mem-merge` property in the
same VM's `machine_type` is rejected. A `mem-merge` property that reaches the
machine type another way, with `memory_merge: false`, fails at VM start with the
same diagnostic. A `mem-merge` property in `machine_type` without `memory_merge`
continues to work as before.

Changing this setting uses `vm stack up`'s restart flow and preserves the machine
and its disks. An in-guest reboot alone does not apply it. It can be combined
with `hugetlb_backed: true`, where it changes nothing in practice because KSM
never merges HugeTLB pages.

## Persistent TPM 2.0

Set `vms.<name>.tpm: {}` to give a VM a TPM 2.0 that keeps its state across
guest reboots, `vm stop`/`vm start`, and daemon restarts, as a hardware TPM
does. Omit `tpm` for a VM without a TPM. `tpm` is a mapping so TPM settings can
be added later; it has no keys yet, so the only accepted value is the empty
mapping. Booleans such as `tpm: true` and unknown keys are rejected.

```yaml
vms:
  host:
    image: library/ubuntu-arm64:latest
    arch: aarch64
    tpm: {}
```

`vm` runs one swtpm emulator per running VM and attaches it as `tpm-crb` on
x86_64 and `tpm-tis-device` on AArch64 `virt`, so firmware and the guest kernel
discover it without extra configuration. The host needs the `swtpm` and
`swtpm-tools` packages, which `vm host setup --apply` installs and `vm doctor`
checks; starting a TPM VM without them fails before QEMU starts.

Like a manufactured TPM, a new TPM gets an endorsement-key (EK) certificate and
a platform certificate, so attestation services that require an EK certificate
accept it. One manufacturer CA in the state directory, `<state>/tpm-ca`, signs
every TPM in that state directory. If the directory holds no CA when the first
TPM is created, swtpm creates one there. To use your own CA, place its
`signkey.pem` and `issuercert.pem` in `<state>/tpm-ca` (mode 0700) before the
first TPM VM starts. Attestation services trust `issuercert.pem` (and its root,
`swtpm-localca-rootca-cert.pem`, when swtpm created the CA). A CA that swtpm
creates is built in `<state>/tpm-ca.creating` and moved into place only once
its signing key and issuer certificate exist, so an interrupted first start
leaves no CA and the next start creates it again. vmctl never modifies a CA
that has both files. If `<state>/tpm-ca` holds only part of a CA, vmctl
rebuilds it only when swtpm created it and it has issued no certificate (no
`certserial`); otherwise the VM does not start and reports the CA, because
replacing it would invalidate the certificates of every TPM it signed, or
replace an operator's key.

The TPM state lives in the machine's storage directory, so its EK and NV
indexes are unique to that machine and are destroyed with it; a recreated
machine gets a new TPM identity. Deleting a machine removes its TPM state
before its record, so an interrupted delete is retried rather than leaving the
endorsement key on disk. Adding or removing `tpm` uses `vm stack up`'s
restart flow and keeps the machine and its disks. Removing it keeps the stored
TPM state, so adding it back restores the same TPM.

A new TPM is manufactured in a staging directory next to its state directory
and moved into place only after its certificates are written, so an interrupted
manufacture leaves no TPM state and the next start manufactures it again. A
TPM state directory without vmctl's manufacturing record is treated as
unfinished and manufactured again. If the record exists but is damaged, the VM
does not start; remove the TPM state directory to manufacture a new TPM, which
changes the machine's TPM identity.
