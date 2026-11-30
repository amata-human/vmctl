<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Device filesystem

vmd supplies a filesystem scoped to one logical device. Every device file read
and write, including calls made by storage libraries, must use this capability.
Direct host filesystem access is outside the supported API. Native code remains
trusted and runs in QEMU's process; this contract does not claim process sandboxing.

Call `setup.UseFilesystem()` in the device's [setup callback](device-interfaces.md).
`vm device package build` records the capability in the package's device descriptor,
alongside its identity and ports:

```json
{
  "abi": 2,
  "name": "persistent-device",
  "filesystem": true,
  "ports": {
    "client": {
      "pci": {"vendor_id": 4660, "device_id": 4592, "class_id": 2176, "revision": 1},
      "bars": [4096]
    },
    "server": {
      "pci": {"vendor_id": 4660, "device_id": 4593, "class_id": 2176, "revision": 1},
      "bars": [4096]
    }
  }
}
```

This is device package metadata. Stack YAML and PCI interface fields do not
change. Omitting `filesystem`, or setting it to false, grants no filesystem.
All platform variants of a package release must agree on the declaration.

## API

Setup exposes logical-device services through `setup.VMD()`, separately from
peer messaging. After declaring `UseFilesystem`, acquire `setup.VMD().FS()`
inside `OnAttach` and pass the capability to the workers started there.
Metadata generation runs setup but skips `OnAttach` and grants no filesystem.

`VMD().FS()` returns `(device.FileSystem, error)`. Acquiring the capability does no
file I/O. Undeclared access fails with `fs.ErrPermission`. The filesystem embeds
`io/fs.FS`, so `fs.ReadFile`, `fs.ReadDir`, `fs.Stat`, and `fs.WalkDir` work. Its
writable operations are:

| Method | Behavior |
| --- | --- |
| `OpenFile(name, flags, perm)` | Opens a file using standard `os.O_*` flags; returns `device.File`. |
| `MkdirAll(name, perm)` | Creates directories within the device namespace. |
| `Rename(old, new)` | Atomically renames an entry within the filesystem. |
| `Remove(name)` | Removes one file or empty directory. |
| `Sync(name)` | Synchronizes a file or directory, including the root `.`. |

The local provider also implements `device.LockedFileSystem`. Its
`WithLock(ctx, name, action)` serializes a worker callback against other
attachments using the same lock filename. Waiting honors cancellation, and
closing the descriptor or exiting the process releases the advisory lock.
Never remove or replace a lock file. The callback may use ordinary filesystem
operations; locking and its callback must run outside frontend callbacks.
Devices requiring this optional capability must report its absence as an error.

File handles implement read, write, positional read/write, seek, truncate, stat,
sync, and close. Directory handles also support `fs.ReadDirFile`. Neither the
filesystem nor its handles expose host paths, raw descriptors, or `*os.File`.
The filesystem itself has no device-callable Close method; vmd owns its lifetime.

Names follow `fs.ValidPath`: relative, slash-separated paths, with `.` for the
root. Absolute paths and `..` components are rejected. The local provider uses
`os.Root` to prevent symbolic-link traversal outside the root. File creation
permissions may contain only `0600` bits; directory permissions only `0700` bits.
The API does not offer links, ownership changes, mmap, or arbitrary host syscalls.

## Lifetime and persistence

Storage belongs to the logical device ID in one vmd catalog. Local attachments
share its namespace, while separate devices using the same immutable library
have independent filesystems. Pairing devices across catalogs does not replicate
storage; a device's peer protocol handles any remote coordination.

vmd creates storage when it creates an opted-in device. Attachment restarts and
VM attachment removal retain it. Explicit device removal, including `vm stack
down`, removes it under the existing device lifecycle. Existing missing storage
is an error and is never silently recreated. Compatible device package updates
through `stack up` retain these files and device identity; the replacement must
keep the same descriptor, including filesystem support. Device code owns any
persistent-format migration. This does not add a DPU-only replacement command.

Run filesystem operations in a worker. They may block and must not run in BAR,
reset, or interrupt callbacks. Register an `OnClose` callback that stops and
joins workers and returns unreported cleanup errors. Report terminal worker
failures promptly at the worker's reporting boundary, with device and port
context; waiting until shutdown can hide a failed initialization indefinitely.
Do not return already-logged failures again from `OnClose`. Cleanup must tolerate
workers not having started. Runtime shutdown calls `OnClose` before revoking the
filesystem and closing remaining file handles. Subsequent operations fail with `fs.ErrClosed`,
including writes through a previously opened handle. Closing one attachment leaves other
attachments' capabilities usable.

Write and Close do not imply durability. For a durable replacement, write a
temporary file, Sync it, Close it, Rename it over the destination, then Sync the
parent directory. Sync newly created directories and their parents as needed.
Handle every error; a failed Sync must not become a successful guest command.
Concurrent individual operations are supported, but read/modify/write sequences
are not transactions. Devices coordinate writers through their peer protocol.
vmd provides no firmware schema, database, or single-owner-port policy.

Storage libraries must use this interface too. A database driver that opens a
host filename directly needs an adapter or a different persistence format.

## Compatibility

The native C ABI remains version 2. Rebuilding old direct-factory sources requires
[migrating to RegisterSetup](device-interfaces.md#migrating-from-direct-factories).
Libraries built with this SDK validate the expected PCI interface in the private
launch configuration. Storage-enabled packages also require a vmd and SDK that
support the private filesystem grant. No state database migration is required.
