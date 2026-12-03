<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Canonical machine specification

Machine creation resolves canonical desired configuration into one
`ResolvedMachineSpec` before it constructs a durable `domain.Machine`. The
specification is an ephemeral application value, not a second state record and
not a public API.

The resolver is pure: callers resolve image and network references
before invoking it. It applies defaults and precedence, validates cross-field
constraints, deep-copies mutable inputs, and records source provenance. A
resolved specification can contain guest environment values because the
creation application needs them. Its provenance contains only field names,
environment variable names, and source labels; it never contains environment
values.

## Current input inventory and precedence

Sources are listed from lowest to highest precedence. An absent higher source
does not erase a lower value unless stated otherwise.

| Effective field | Sources and precedence | Validation and normalization | Durable field and stack drift behavior |
| --- | --- | --- | --- |
| machine identity and owner | generated UUID, CLI `--name` or a randomly generated name for standalone VMs, stack machine name and ownership for stack VMs | catalog registration checks UUID, name, and ownership conflicts | `ID`, `Name`, `Stack`; stack adoption checks ownership before reuse |
| image identity | explicit CLI or stack selection | the catalog resolves tag, UUID, or hash before canonical resolution | `Image`, `BackingImageID`, `BackingImageHash`; stack drift compares the complete resolved identity and backing hash |
| architecture | host ISA; stack `arch`; `create --arch` or `run --arch` | empty or `host` selects the host ISA. `x86`, `x86_64`, and `amd64` normalize to `x86_64`; `aarch`, `aarch64`, and `arm64` normalize to `aarch64`. The selected ISA must match image metadata, so cross-ISA execution is intentional rather than inferred from an image. | canonical `Arch`; stack drift compares the resolved value |
| CPU model | empty platform value; inherited image `vm.cpu_model`; stack `cpu_model` | Native KVM defaults to `host`; TCG defaults to `cortex-a72` for aarch64 and portable `qemu64` for x86_64. An image layer inherits its parent CPU model when its build metadata omits one. A stack value is the final override and is passed as one QEMU `-cpu` expression. | `CPUModel`; stack drift compares the inherited or overridden expression. An empty value defers the acceleration-specific default to runtime launch |
| primary disk attachment controller | platform `virtio-blk-pci`; stack `volumes.default.controller` override | Accepts `virtio-blk-pci` or `nvme`. Omitted and explicit virtio are equivalent. | `domain.Machine.PrimaryDisk.Controller`; a change requires recreation |
| machine type, SMBIOS manufacturer, product, and serial, NIC model, firmware | platform empty; stack `smbios.manufacturer`, `smbios.product`, `smbios.serial`, `nic_model`, and `firmware` overrides | QEMU selects an architecture-appropriate machine and `virtio-net-pci` NIC by default. A missing or inaccessible KVM device selects TCG, as does a recognized ARM host-CPU probe failure during automatic KVM startup; both paths emit a warning. Cross-ISA guests also use TCG. An explicit machine `accel=` option takes precedence and is never replaced by the automatic probe. SMBIOS values are mirrored into the system and baseboard records and must not contain commas or newlines; relative firmware paths resolve from the stack file directory. | matching `domain.Machine` fields; stack drift compares every resolved value |
| CPU count and memory | platform 2 CPUs and 2048 MiB; image metadata; non-zero stack/CLI override | both resolved values must be greater than zero; a negative explicit value reaches the same resolved-resource diagnostic | `CPUs`, `MemoryMiB`; stack drift compares effective values and restart-reconciles changes while preserving machine identity and disk |
| Default boot order | omitted preserves existing behavior; stack `boot_order` | ordered `{source: network}` and `{source: disk}` objects, in either order; BMC selections override it; reservations snapshot the default and one-time selections return to it | `BootOrder`; persisted; stack drift updates the next-launch default without restarting or recreating the guest |
| Netboot protocols | platform empty (firmware default); stack `netboot.protocols` | a set of `pxe` and `http`, not an order; `[pxe, http]` is the firmware default and is stored as unset; `[http]` requires firmware and QEMU receives EDK2's `IPv4PXESupport` and `IPv6PXESupport` `fw_cfg` settings as `no`; `[pxe]` is rejected because EDK2 has no runtime setting that disables UEFI HTTP boot | `NetbootProtocols`; persisted; stack drift requires recreation |
| HugeTLB backing | platform `false`; stack `hugetlb_backed` boolean | host default-size HugeTLB pool and allocation permission required when enabled | `HugetlbBacked`; persisted and restart-reconciled without replacing the disk |
| Memory merging | platform enabled (QEMU default); stack `memory_merge` boolean | `false` adds `mem-merge=off` to the QEMU machine; a `mem-merge` property in the machine type conflicts with the stack field | `MemoryMergeDisabled`; persisted and restart-reconciled without replacing the disk |
| TPM 2.0 | platform `false`; stack `tpm` mapping (`tpm: {}`) | `swtpm` and `swtpm-tools` on the host when enabled | `TPM`; persisted and restart-reconciled without replacing the disk; state in the machine storage directory |
| NIC attachments | CLI or normalized stack NIC order after every network reference is canonicalized | CIDRs and MACs normalize at the adapter; networks cannot repeat; each attachment receives a stable identity and lowest available slot; catalog registration rechecks MAC conflicts | ordered `NICs` with stable `AttachmentID` and `Slot`; stack drift compares the complete canonical attachment values |
| egress and publications | platform disabled; stack/CLI can enable egress; publications come from stack/CLI | publications require effective egress; the current stack schema additionally requires explicit `allow_egress: true` when `publish` is declared; publication endpoints and catalog conflicts are validated before registration and transactionally rechecked | `AllowEgress`, `Publications`; stack drift compares effective egress and ordered normalized publications |
| guest environment | stack values | names, values, count, and encoded size are validated; values stay out of diagnostics, traces, provenance, and private operation snapshots | `Env`; stack drift compares effective values but diagnostics reveal only that the environment changed |
| readiness and health | image registration; stack or `--probes-file` override | probe files and image metadata normalize before resolution; the canonical resolver composes the effective registration; waiting for a disabled readiness probe fails before creation | `ImageProbes`, `ProbeOverride`, `Probes`; stack drift compares defaults, overrides, and effective probes |
| boot-once-network and SSH user | platform `vm` SSH user when no image exists; image metadata replaces it and supplies boot-once-network | the bound BMC may separately arm transient one-shot network boot state; that state does not change resolved machine intent | `BootOnceNetwork`, `SSHUser`; stack drift compares both resolved values, while `BootSetting` and `BootIntent` are runtime control state |
| vsock CID | deterministic derivation from the generated machine UUID | catalog registration rechecks uniqueness | `VsockCID`; stack drift compares the deterministic value |

Project configuration currently selects the state directory but contributes no
machine fields. Runtime state, disk paths, config-drive paths, QEMU locators, and probe
observations are deliberately excluded from the canonical desired
specification.

### Disk attachment controllers

`volumes.default.controller` selects the controller for the implicit primary-disk
attachment. Each named-volume attachment selects its own controller using
`volumes.<binding>.controller`. Both accept `virtio-blk-pci` (the default) or `nvme`.
The `default` attachment is implicit and derives its backing disk from `image`;
omitting it retains the existing default. It accepts only `controller`.
The controller belongs to the attachment, so a retained backing volume can be
reattached through a different controller. Config drives retain virtio.
NVMe boot requires compatible guest firmware and an operating system with NVMe
support. A primary-controller change requires recreation; a named-volume
controller change requires a guest restart and preserves its PCI position.

Schema 59 stores the primary controller in a primary-disk attachment table and
named-volume controllers in their attachment rows. It preserves machine IDs,
disk paths, and existing virtio defaults. Earlier NVMe preview selections in
`machines.disk_model` move to the primary attachment. Preview schema 52 (or
that preview advanced to 53) also receives the missing media-slot migration
without changing attachment order.

### One-shot network boot

On new machine creation, the image's `BootOnceNetwork` preference initializes
a one-time network `BootSetting`. An accepted start or restart saves an immutable
`BootIntent` before runtime effects. Launch uses that reservation, never the
immutable image preference. Observed execution consumes the matching one-time
setting and completes the intent; interrupted accepted work remains recoverable.
A later selection changes the future setting without changing an accepted
reservation, and completion cannot consume a newer selection. The legacy BMC
disk selection clears the future override; the generic API can instead select
an explicit one-time disk boot. Persistent settings remain effective after boot.
See [boot selection and recovery](bmc-media-boot-once.md) for the full contract.

Existing machine records are not re-armed on upgrade. Their pending or reserved
requests are honored as stored, even when their image still declares network
boot. This deliberately defaults legacy machines with no pending request to
disk: old stopped records cannot reliably distinguish an unbooted machine from
an installed machine. A legacy unbooted PXE target needs an explicit network
boot request from its bound BMC before starting. Clones retain the cloned disk
and do not inherit pending boot requests or re-arm the image preference.

## Application boundary

`internal/machinespec` owns the dependency-neutral input, resolved value,
precedence, provenance, and cross-field validation. It depends only on domain
values and the established guest-environment and probe normalization helpers;
it does not depend on CLI, stack, lifecycle, or state
packages.

The imperative architecture override is available on both creation paths:

```sh
vm create --name arm-node --image demo/arm --arch aarch64
vm run --name arm-node --arch aarch64 demo/arm
```

On an x86_64 host these commands use `qemu-system-aarch64` with TCG. On an
aarch64 host, omitting `--arch` selects aarch64 and uses KVM when available.
For performance, the preferred heterogeneous-lab workflow places x86_64
machines on amd64 hosts and aarch64 machines on arm64 hosts, then pairs the
managed networks that should be shared. Placement remains an operator decision;
the resolver never selects a remote host or migrates a machine.

`vm start` accepts a QEMU accelerator policy:

```sh
vm start --accelerator tcg test-node
```

For a new imperative machine, create its stopped definition first and then
start it with the required policy. A stack VM may declare the same policy at
`vms.<name>.accelerator`.

`auto` is the default and preserves automatic KVM selection with a warning and
TCG fallback. `tcg` forces software emulation even when `/dev/kvm` is
available. `kvm` requires a native-architecture guest and an accessible KVM
device; it fails with an actionable diagnostic instead of falling back. A
requested policy that conflicts with an explicit `accel=` machine-type option
fails before QEMU launches. The active runtime records the selected policy so
ordinary restarts and guest BMC power cycles preserve it. The policy is runtime
state for imperative machines and declarative machine intent when set in stack
YAML. A missing stack value or legacy persisted runtime value normalizes to
`auto`.

The imperative and stack adapters each resolve their surface-specific
references and network attachments, then invoke the same resolver. One mapper
converts the result into the durable machine registration consumed by
`MachineService.Create`. Stack drift re-resolves desired intent with the
existing machine identity and compares all canonical persisted fields; runtime
and probe observations remain excluded.
