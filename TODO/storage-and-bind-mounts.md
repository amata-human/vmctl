<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Persistent storage and bind mounts

Status: partially implemented; the format 0.4 named raw-volume slice is implemented, bind mounts remain planned

Priority: MEDIUM

## Motivation

Machines currently receive one writable overlay derived from their boot image.
Useful clusters also need persistent data disks and controlled access to host
directories. These are different storage classes:

- block volumes are durable virtual disks with VM-independent lifecycle; and
- bind mounts expose a host directory tree to a guest filesystem.

The CLI and YAML stack format should model both explicitly rather than hiding
them behind arbitrary QEMU arguments.

## Scope

The implemented first slice provides stack-owned sparse raw block volumes in
format 0.4, ordered VM attachments, exclusive single-machine ownership,
read-only mode, stable guest-visible identity, crash-recoverable create/delete,
and list/inspect/remove commands. Volumes outlive machine destruction and
ordinary stack teardown.

Remaining work includes imperative create/attach/detach, clone behavior,
optional additional block formats, and host-directory bind mounts. Bind mounts
need a rootless filesystem-sharing backend, explicit helper lifecycle,
persisted runtime intent, and a separately approved stack schema.

## Non-goals

- Distributed storage, Ceph/RBD, iSCSI, NFS, or cloud volume APIs.
- Live migration.
- Online disk resize or filesystem resize.
- Crash-consistent multi-disk snapshots.
- Sharing one writable block volume among multiple running VMs.
- Passing arbitrary host block devices through to guests.
- Automatically mounting or formatting block volumes inside arbitrary guests.
- Making bind mounts available before the guest loads the appropriate driver.

## Future CLI and data model

### Named block volumes

```sh
vm volume create --size 40GiB node1-data
vm volume list
vm volume inspect node1-data
vm volume clone node1-data node1-data-copy
vm volume destroy node1-data
```

Attach at machine creation/run time:

```sh
vm run --name node1 \
  --volume node1-data:name=data \
  cluster/node
```

Proposed repeatable syntax:

```text
--volume <source>[:name=<guest-name>][:ro]
```

The parser should use a structured repeatable flag internally rather than
loosely splitting arbitrary punctuation. A future long form may be introduced
if the short form becomes ambiguous.

### Bind mounts

```sh
vm run --name builder \
  --mount type=bind,source=./src,target=/workspace,readonly \
  build/node
```

Rules:

- `source` is a host directory; relative CLI paths resolve from the caller's
  current directory, while YAML paths resolve from the stack file directory.
- `target` is the intended guest mount point and is stored as metadata. The
  first backend supplies a filesystem tag; guest policy performs the mount
  unless an image-specific agent applies it.
- Bind mounts default to read-write only after explicit security review; a
  safer first version may require `readonly` unless `readwrite` is stated.
- Duplicate guest names/tags or targets are rejected.
- Bind sources must exist and be directories before VM launch.

Post-creation attach/detach should initially require a stopped machine. Live
hotplug is later work.

### Implemented YAML representation

```yaml
volumes:
  node1-data:
    size: 40GiB

vms:
  node1:
    volumes:
      - source: node1-data
        read_only: false
```

Format 0.4 does not define external volumes, filesystem intent, guest mount
points, or bind mounts. Any future YAML representation for those capabilities
requires separate schema approval.

### Data model

Named volume state:

```go
type Volume struct {
    ID        string    `json:"id"`
    Name      string    `json:"name"`
    Path      string    `json:"path"`
    SizeBytes int64     `json:"size_bytes"`
    Phase     string    `json:"phase"`
    Stack     string    `json:"stack,omitempty"`
    CreatedAt time.Time `json:"created_at"`
}
```

Machine attachment intent:

```go
type VolumeAttachment struct {
    VolumeID string `json:"volume_id"`
    Name     string `json:"name"`
    Path     string `json:"path"`
    ReadOnly bool   `json:"read_only,omitempty"`
}
```

Volume attachments store volume UUIDs. Bind mounts store a normalized host
path and portable source text where stack ownership requires it. Runtime state
records disposable helper PID/socket paths separately.

The boot disk remains distinct from additional storage in the first migration.
A later model may unify them only if boot overlay ownership and volume
lifecycle remain obvious.

## Block volume behavior

- A created volume is sparse by default.
- The implemented format is raw; `vm` does not own a filesystem or partition table.
- Virtual size is parsed from explicit binary units and stored in bytes.
- A volume has a stable UUID and filesystem path under the state directory.
- QEMU receives an explicit raw drive and a virtio block frontend with a stable
  serial derived from the volume UUID.
- Guest-visible serial or WWN is derived from the attachment/volume UUID so
  guest configuration does not depend on `/dev/vdb` ordering.
- Every attachment is exclusive to one managed machine, including read-only.
- Destroy fails while any machine references the volume.
- Machine clone does not clone external named volumes by default. An explicit
  deep-storage clone mode may copy them.
- Stack `down` retains named volumes unless `--volumes` is explicit.

## Bind-mount backend

Prefer virtio-fs for the primary implementation. It presents a filesystem to
the guest using a vhost-user filesystem device and a `virtiofsd` backend.
Because the backend needs access to guest shared memory, enabling a bind mount
changes QEMU memory configuration to a shareable memory backend and must be
tested alongside KVM, NUMA arguments, and multiple mounts.

Lifecycle:

1. Validate and normalize the source directory.
2. Create a per-machine/per-mount runtime directory and Unix socket.
3. Start one `virtiofsd` per mount or a deliberately shared helper if supported
   safely.
4. Wait for the socket to become ready with a bounded deadline.
5. Launch QEMU with the corresponding vhost-user-fs device and stable tag.
6. Retain helper PID identity in runtime state.
7. Stop and verify the exact helper process during VM cleanup.
8. Reconcile stale sockets/processes without signaling recycled PIDs.

9p may be retained only as an explicit fallback profile. Its security models
have ownership and host-tooling tradeoffs; it must not silently replace
virtio-fs because the observable semantics differ.

## Guest contract

The runtime can expose storage hardware but cannot assume every guest mounts or
formats it correctly.

For block volumes:

- stable serial/name metadata identifies the disk;
- formatting is image/application policy; and
- an optional future guest agent may apply declarative filesystem intent.

For bind mounts:

- QEMU exposes a stable filesystem tag;
- the image may mount it through build-time systemd/fstab configuration; and
- a future guest agent may mount it at the declared `target`.

`vm` must not report a target path as mounted merely because the host backend
is running.

## Security model

Bind mounts intentionally give a guest access to host files and require a
strong boundary:

- canonicalize source paths and inspect every existing parent component;
- define symlink behavior explicitly and prevent validation/use races where
  practical;
- deny broad sensitive paths by default, including the workspace/state root,
  device filesystems, procfs/sysfs, and the user's SSH/config directories;
- never infer a bind source from an unresolved environment variable;
- preserve read-only mode through both backend and guest device configuration;
- document UID/GID mapping and xattr behavior;
- ensure a guest cannot escape the exported tree through crafted paths;
- ensure stack `down` never deletes bind-source contents; and
- print the resolved host path in dry-run/normalized output for review.

An explicit override may permit advanced paths later, but it must be noisy and
scoped to one mount—not a global disable switch.

## Ownership and deletion

- Volumes created imperatively are user-owned and survive machine deletion.
- Stack-owned volumes survive ordinary `stack down` and are deleted only by
  `stack down --volumes` or an explicit volume command.
- External volumes and bind paths are never deleted by stack lifecycle.
- Destroy operations resolve exact UUID/name targets and display references
  blocking deletion.
- Failed volume creation removes incomplete files only after verifying the
  exact path belongs to that operation.

## Implementation phases

1. Implemented: size parsing, volume domain/store operations, UUID-prefix
   resolution, and list/inspect/remove CLI commands.
2. Implemented: stack attachment state and single-machine exclusivity.
3. Implemented: QEMU raw block attachment and stable guest device identity.
4. Partially implemented: clone/destroy/recovery rules; live block integration
   remains outstanding.
5. Probe and package the minimum supported `virtiofsd` dependency.
6. Implement rootless bind helper lifecycle and shareable QEMU memory.
7. Add guest metadata and a minimal image/example that mounts virtio-fs.
8. Partially implemented: format 0.4 integrates volume declarations; bind
   declarations remain unapproved and outstanding.
9. Add security documentation, acceptance evidence, and remove this TODO after
   completion.

## Verification strategy

- Quantity parsing tests for valid units, overflow, zero, and malformed sizes.
- Atomic volume-state and partial-file cleanup tests.
- UUID-prefix and ambiguity tests matching other resources.
- Exclusive-writer and read-only sharing tests.
- QEMU command tests for multiple block nodes, stable serials, and PCI/device
  address allocation.
- Clone and destroy reference-integrity tests.
- Bind path tests for relative paths, symlinks, missing directories, sensitive
  paths, and read-only enforcement.
- Helper identity/recycled-PID tests and stale socket reconciliation.
- Live rootless tests that write/read a persistent disk across VM recreation.
- Live read-only and read-write virtio-fs tests using a temporary host tree.
- Negative guest escape and host-file mutation tests.
- YAML stack `down` tests proving named volumes persist and bind contents are
  untouched.
- Race tests, vet, and whitespace checks.

## Acceptance criteria

- A named raw volume can be created by a stack, attached and formatted by a
  guest, retained across machine recreation, and explicitly destroyed.
- A volume cannot be attached to two managed machines, regardless of mode.
- Volume UUID prefix matching and destroy behavior are consistent with machines
  and networks; imperative creation, completion, and clone remain future work.
- A host directory can be exposed read-only and read-write through virtio-fs
  without running `vm` or QEMU as root.
- Read-only bind mounts cannot mutate host content.
- Stopping/destroying a VM cleans its bind helper processes and sockets without
  deleting source content.
- Named volumes survive machine deletion and stack down by default.
- Storage works alongside multi-NIC file-descriptor passing and host-routed
  egress.
- No unit test depends on real workstation paths, devices, mounts, or process
  IDs.

## Risks

- virtio-fs shared-memory requirements alter QEMU memory and NUMA behavior.
- `virtiofsd` version, packaging, and sandbox behavior vary by distribution.
- Host/guest UID mapping may surprise users or weaken isolation.
- Bind mounts substantially enlarge guest access to host data.
- QEMU device/PCI address allocation can collide with NICs, vsock, and future
  devices.
- Volume locking and stale QEMU processes can block recovery.
- A mistaken ownership decision could delete durable user data.
- Image cloning semantics become confusing when boot disks and named volumes
  are treated differently.

## Unresolved decisions

- Whether bind mounts default to read-only or require an explicit mode always.
- Whether virtio-fs is mandatory or 9p is supported as a named fallback.
- Whether one `virtiofsd` serves multiple mounts for a VM.
- Which sensitive host paths are denied by default.
- Whether qcow2 or another managed volume format is added after raw.
- Whether read-only multi-attach is permitted after the initial exclusive model.
- Whether machine clone offers an explicit deep copy of named volumes.
- Whether guest filesystem/mount intent belongs in this plan or a guest-agent
  plan.
- How stack ownership interacts with imperatively adopted volumes.

## Primary references

- [QEMU vhost-user backends and virtio-fs](https://www.qemu.org/docs/master/system/devices/virtio/vhost-user.html)
- [QEMU filesystem passthrough options](https://www.qemu.org/docs/master/system/qemu-manpage.html)
- [QEMU block drivers](https://www.qemu.org/docs/master/system/qemu-block-drivers.html)
- [QEMU storage daemon](https://www.qemu.org/docs/master/tools/qemu-storage-daemon.html)
