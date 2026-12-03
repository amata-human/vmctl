<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Boot inserted BMC media once

A BMC can select one exact inserted, read-only virtual-media volume for its
target's next boot. It sends the selection over AF_VSOCK to host CID 2, port
4051, then sends a separate power-on or reset request. The daemon identifies
the BMC from the kernel-reported peer CID and its existing `power_target`
binding. The request accepts an opaque media ID, never a target ID, host path,
guest device name, or media-slot serial.

This is a runtime operation. It adds no stack YAML fields and does not change
the target's persistent boot policy. Media creation, insertion, and ejection
continue to use the virtual-media protocol on port 4052. Selecting media does
not make data-only media bootable: the uploaded block image must contain a
bootloader compatible with the target's architecture and firmware. A primary
disk is required.

BMC media and native-device uploads such as RShim use the same media selection,
content verification, read-only attachment, execution gate and recovery path.
The BMC protocol still requires its own inserted media and power binding; a BMC
cannot select a device-owned upload. See the
[shared boot architecture](device-lifecycle-design.md#shared-media-boot-model-and-execution).

Installer media should have filesystem labels and UUIDs distinct from the
primary OS. Duplicate identifiers can make a guest bootloader or root-device
lookup choose the wrong filesystem even when firmware selects the correct disk.

## BMC guest commands

The BMC image's `vm-bmc-virsh` shim provides explicit extensions for this
operation:

```sh
vm-bmc-virsh boot-once-media power-target MEDIA_ID
vm-bmc-virsh boot-selection power-target
vm-bmc-virsh reset power-target
```

For a powered-off target, use `start` instead of `reset`. To cancel the pending
selection without resetting, ejecting media, or changing a reserved restart:

```sh
vm-bmc-virsh boot-default power-target
```

Clearing the selection returns to the stack's `boot_order`, or the legacy disk
policy when it is omitted. Boot-selection reads report the next effective
source, including this default, separately from any already accepted boot.

The shim checks the response version and the exact selected media ID. An older
daemon rejects the new operation; an absent or mismatched acknowledgement is
an error. Existing `dumpxml`/`define` disk/network behavior remains available.
An older shim cannot represent a pending media selection as domain XML and
fails explicitly.

These extensions are BMC vsock operations. They do not change bmc-mock's
Redfish routes. A Redfish `Cd` boot override reaches the shim as a
CD-first domain definition, and the shim turns it into a one-time media boot of
the medium inserted at bmc-mock's `Cd` drive, or of its `ConfigCd` medium when
only that one is inserted. The override replaces a pending selection, as a
one-time CD boot does on hardware. `Hdd` and `UefiTarget` overrides do not
identify an attachment: the modeled medium is a read-only virtio block device,
and its opaque media ID is neither a disk nor a UEFI device path. The DPF proxy
and installer integration remain a separate follow-up.

## Vsock wire protocol

Each connection carries one JSON request, terminated by a newline, and one
JSON response. Select an already-inserted media ID:

```json
{"version":1,"operation":"set_boot_media","media_id":"MEDIA_ID"}
```

The successful response acknowledges the exact pending selection:

```json
{"version":1,"selection":{"pending":{"boot_device":"media","media_id":"MEDIA_ID"}}}
```

The generic API selects disk, network, or inserted media with the same lifetime:

```json
{"version":1,"operation":"set_one_time_boot_option","one_time_boot_option":{"source":"network"}}
{"version":1,"operation":"set_one_time_boot_option","one_time_boot_option":{"source":"disk"}}
{"version":1,"operation":"set_one_time_boot_option","one_time_boot_option":{"source":"media","media_id":"MEDIA_ID"}}
```

Network preserves the existing firmware-controlled discovery behavior. The
request does not supply an HTTP URL or force firmware to use HTTP rather than
PXE. The daemon resolves media ownership and content identity from its catalog.

Query the future setting and any accepted reservation:

```json
{"version":1,"operation":"boot_selection"}
```

For example, a media boot may already be accepted while network is selected
for the following boot:

```json
{"version":1,"selection":{"pending":{"boot_device":"network"},"reserved":{"boot_device":"media","media_id":"MEDIA_ID"}}}
```

`reserved` is present during either an accepted start or restart. `pending`
reports the current setting, which remains selected until successful execution
consumes it or a later selection replaces it. The legacy `disk` response also
represents absence of an override. The generic disk request is an explicit
one-time disk selection. There is no separate media-attempt state machine.

Use the existing protocol to cancel pending intent or issue power operations:

```json
{"operation":"set_boot_device","boot_device":"disk"}
{"operation":"apply","action":"ForceRestart"}
```

Do not include `version` or `media_id` with legacy operations. Unsupported
versions, fields, and values fail explicitly. Errors use the existing
`{"error":"summary"}` response and disclose no host paths or ownership IDs.

## Reservation, replacement, and recovery

A power-on or restart acceptance durably saves an immutable boot reservation
before acknowledging the client and before starting runtime effects. The daemon
continues that accepted work independently of the request connection and its
deadlines. Setting a boot option alone does not start a VM.

A newer selection replaces the future setting without changing an accepted
reservation. Each selection has an identity; completion of an older selection
cannot consume a newer selection of the same device. An explicit stop, deletion,
or superseding stop operation cancels the accepted boot. A caller timeout does
not cancel it or recommend manual ForceOff/reselection.

Recovery observes the exact runtime generation and process identity:

- An executing runtime is adopted and its completion committed.
- A paused runtime finishes launch setup and resumes; process existence alone
  is not boot completion.
- A proven absent runtime releases its owned networking and the accepted boot
  retries with a new generation.
- Unavailable observation retains the intent and retries with bounded backoff.
  Identity mismatches and invalid configuration remain visible obstructions.

The running runtime, consumption of the reserved one-time selection, removal
of accepted intent, and completion of an active associated power request commit
in one transaction. A failed final commit retries observation of the same
runtime. Completion means guest CPUs are executing; cloud-init, Scout, and OS
readiness are separate. A later normal guest shutdown stays stopped.

Media is a source value in this lifecycle. The daemon validates the exact media
ID, content digest, read-only access, and BMC/target ownership at launch and
before resuming an interrupted paused launch. It does not interpret installer
contents. Ejection cannot silently substitute another device. Successful boot
does not eject media, and an explicit later selection can boot the same media
again.

For one-time media and network boot, QEMU snapshots the selected device's boot
priority while CPUs are paused. Before execution, vmctl restores the configured
`boot_order` for subsequent guest resets, or removes the temporary priority when
no explicit default exists. Persistent selections
retain their priority and remain effective for later boots.

Firmware connects only boot-order devices. While a one-time media boot is
armed, the other inserted media follow the primary disk in the boot order, so
the booted media can read a companion medium such as a configuration image.
Their runtime priority is removed with the selected medium's while CPUs are
paused, so a later guest reset of the same QEMU process does not fall through
to a companion medium. Otherwise inserted media are not in the boot order: an unbootable disk never
falls through to them, and a diskless machine does not boot them. The guest
operating system still sees every inserted medium. Stack data volumes are
never in the boot order.

The library test `bmc/companion-media` (`just test-library bmc/companion-media`)
checks this through Redfish before any operating system starts: a UEFI Shell
booted once from `Cd` must see the marker file on the inserted `ConfigCd`.
Without the companion boot index, EDK2 leaves that medium unconnected. A
standalone QEMU run of the same layout on AAVMF and OVMF (edk2 2024.02)
reported the companion missing without an index and visible with one.

## Storage migration

Schema 49 replaces `machine_restarts`, `machine_media_boot`, and
`machines.pending_boot_once_network` with `machine_boot_settings` and
`machine_boot_intents`. Runtime generations remain in `machine_runtimes`.
The migration preserves future settings separately from accepted reservations
and drops the obsolete storage transactionally. The existing pre-migration
backup remains the rollback artifact; older binaries cannot open schema 49.

A matching legacy `launching`/`uncertain` media record recovers its exact source,
even when the old request timeout already erased its restart record. A later
pending selection remains independent. Ordinary stopped machines do not acquire
boot intent. Legacy incomplete launches without a trustworthy reserved source,
or without an exact generation, retain an explicit obstruction instead of
silently guessing which device to execute. Inspect those records and explicitly
stop/reselect/start when the intended source cannot be recovered from evidence.

Native-device boot writes the same `media` representation directly into the
existing JSON fields. This adds no database migration. Existing BMC selections
remain unchanged, including their IDs and accepted runtime generations.
Owner-specific authority remains part of the saved selection and is rechecked
before execution.

Background media cleanup respects the target's operation claim while an upload
is active and rechecks its state before removal. This prevents an in-progress
upload from being mistaken for an abandoned creation record.

## Historical validation

Command, protocol, persistence, lifecycle, and recovery behavior have automated
regression coverage. The implementation follows the existing network-once
firmware snapshot approach; QEMU documents per-device priorities in its
[bootindex documentation](https://www.qemu.org/docs/master/system/bootindex.html).

On 2026-09-11 the live x86_64 BIOS test passed inside the required disposable
outer VM with nested KVM, QEMU 10.2.1, and SeaBIOS 1.17.0. A 4 GiB Ubuntu 24.04
marker medium was built and exported through `vm`, uploaded from the BMC over
vsock, and inserted read-only beside an Ubuntu 26.04 primary OS. The guest shim
selected its exact media ID and issued power operations over port 4051.

| Check | Observed result |
| --- | --- |
| Pending selection across daemon restart | Same media ID retained |
| Cold start | One installer marker, then the primary OS kernel and root disk |
| Two guest-initiated reboots | Marker count stayed at one |
| Explicit re-arm and BMC reset | Same medium emitted one new marker |
| Separate network-once request and reset | Request consumed, primary OS resumed, no installer marker |
| Attachment after every check | Same medium remained inserted and read-only |

The primary root was verified as `/dev/vda1`. The fixture still shared auxiliary
boot-partition labels with the primary OS, so guest mounts of `/boot` and
`/boot/efi` were ambiguous; this run establishes BIOS boot selection and primary
root recovery, not UEFI or auxiliary-filesystem behavior. The temporary test
VMs were removed after collecting console evidence.

Those results describe the earlier media implementation; they do not establish
acceptance of the schema-49 lifecycle redesign.

Native ARM UEFI remains unvalidated and requires a suitable KVM environment.
Repeat the checks above there with unique filesystem identifiers before
considering the DPF installation
blocker resolved. Redfish/DPF integration remains separate.
