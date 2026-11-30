<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# BMC virtual media

The vm daemon exposes a small, generic BMC virtual-media API on host AF_VSOCK
CID 2, port 4052. It is independent of any DPU model. The caller is
authenticated from its kernel-reported guest CID, and the daemon derives the
only permitted target from the caller's existing `power_target` relationship.
A request never supplies a target identity or host path.

Virtual media is an opaque, whole block image. The daemon verifies and stores
the bytes, then gives QEMU the image as a read-only raw block device. It does
not partition, format, mount, label, or interpret a filesystem. A BMC adapter
that accepts individual files is responsible for constructing the complete
filesystem image before calling this API.

Each upload is limited to 4 GiB. Retained media is limited to eight objects and
8 GiB per BMC, and 64 objects and 32 GiB across each state directory. The daemon
reserves the declared size before reading the upload body; concurrent uploads
and media awaiting deletion count toward these limits. Capacity becomes
available after storage cleanup and removal of the media record. Existing
media above a limit remains readable and removable, but new uploads are rejected
until enough capacity is released. Delete unused media before retrying a rejected
upload. These limits bound guest consumption; they do not reserve host free space
or combine usage across separate state directories.

## Protocol

Each connection carries one request and one response. A request starts with
one newline-terminated JSON header. `create` immediately follows that header
with exactly `size_bytes` opaque bytes. Other operations have no body.
Responses are newline-terminated JSON. Protocol version 1 supports:

| Operation | Request fields | Result |
| --- | --- | --- |
| `create` | `size_bytes`, `sha256`, then the image body | Creates a detached media volume after its SHA-256 is verified. |
| `list` | none | Lists media owned by the caller's current BMC/target pair. |
| `insert` | `media_id` | Selects a detached volume as read-only attachment intent. |
| `eject` | `media_id` | Removes attachment intent without deleting the volume. |
| `destroy` | `media_id` | Deletes an ejected volume and its backing storage. |

For example, a create header is:

```json
{"version":1,"operation":"create","size_bytes":1048576,"sha256":"<64 lowercase hex characters>"}
```

A successful single-device response uses `device`; `list` uses `media`:

```json
{"version":1,"device":{"id":"<uuid>","size_bytes":1048576,"sha256":"<digest>","created_at":"<RFC3339 time>","inserted":false}}
```

The response deliberately omits the generated volume name, host storage path,
and owner UUIDs. Errors contain a safe summary in `error`; detailed structured
diagnostics remain in the daemon log.

Version 1 accepts images up to 4 GiB and gives an upload at most 30 minutes.
There is no streaming or partial-file operation. An incomplete body, checksum
mismatch, unknown operation, or malformed field fails the request and removes
the incomplete creation intent.

## Attachment and ownership behavior

A BMC/target pair can own and insert multiple media volumes. vmctl imposes no
inserted-media count quota; each BMC adapter may expose its own drive set. Inserting an already-inserted volume and ejecting
an already-ejected volume are idempotent. Destroy requires the volume to be ejected. Media changes are rejected while a
durable target restart is in progress.

Insert and eject change desired attachment state; they do not hot-plug or
hot-unplug a running QEMU process. Any later daemon-controlled QEMU launch uses
the selected image. An in-guest reboot of the same QEMU process keeps the
device it already opened. Each inserted medium takes the lowest slot that no
other inserted medium of the target holds, and its virtio block serial derives
from the BMC/target pair and that slot. Inserted media therefore have
distinct `/dev/disk/by-id/virtio-<serial>` names, and replacing one drive's
medium (eject, then insert) reuses that slot and serial without changing the
other's. Slot 0 keeps the serial of the former single-medium layout.

Stack reconciliation preserves BMC-managed media independently of the YAML
`volumes` list, including when a network or resource change restarts an existing
machine. Do not declare firmware media as a stack data volume. Changes to
declared data-volume membership or read-only settings restart the existing
machine while preserving surviving attachments' PCI positions and inserted media.

Every BMC media volume is owned by the exact BMC/target relationship. Removing
either machine, removing `power_target`, or retargeting the relationship first
ejects and destroys all media owned by the old pair. If storage cleanup fails,
the relationship or machine removal fails instead of orphaning the media.
Startup reconciliation removes interrupted create/delete records.

`vm volume ls` reports ordinary volumes as type `data` and virtual media as
type `media`. `vm volume inspect` shows media ownership and the content digest.
The ordinary `vm volume rm` path refuses media volumes; their owning BMC must
use `destroy`.

BMC and native-device media share the volume catalog, content importer, total
byte budget, boot execution and cleanup infrastructure. Native-device media
has a separate attachment owner and is excluded from this BMC API's lists and
mutations. The ordinary volume-removal command also refuses that media; device
replacement or target destruction removes it through the managed lifecycle.
See the [shared media boot design](device-lifecycle-design.md#shared-media-boot-model-and-execution).
