// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"io"
	"io/fs"
)

// VMD supplies services belonging to the logical device, independently of its
// PCI presentation and peer transport. Device file I/O must use FS, including
// I/O performed by storage libraries. Direct host filesystem access is outside
// the supported device contract; native code is not sandboxed today.
type VMD interface {
	// FS obtains the filesystem declared by the device manifest. Undeclared
	// access fails with fs.ErrPermission. Local attachments share the logical
	// device's namespace; different devices and catalogs have separate storage.
	FS() (FileSystem, error)

	// Chip obtains a scoped handle for a local port. vmd owns the identity
	// and checks each operation's grant or declared device capability, including
	// when the chip VM is off.
	// Handles with console/reset/state support also implement ChipControl.
	Chip(context.Context, string) (ChipPower, error)

	// WatchHost calls notify once on attachment activation, then on actual VM
	// system resets. It runs callbacks serially on the caller's worker and
	// blocks until cancellation or failure. Use it from an OnAttach worker,
	// never a PCI callback. Kexec, PCI reset, reconnect and pause/resume do not
	// produce events. Callback failures terminate observation and are returned.
	// There is one observation per attachment; sessions are not reconnected.
	WatchHost(context.Context, func(context.Context, HostEvent) error) error
}

// FileSystem is the permitted device filesystem API. Names follow fs.ValidPath:
// slash-separated relative names, with "." denoting the root. Operations cannot
// escape the device directory through parent traversal or symbolic links.
// OpenFile accepts the standard os.O_* flags and owner-only permission bits.
// MkdirAll accepts owner-only directory permissions. Rename and Remove cannot
// replace or remove the root. Rename is atomic within this filesystem; durable
// replacement requires syncing the new file before rename and its parent after.
// Sync synchronizes a file or directory, including ".".
//
// Calls may block and belong in device workers, never register/IRQ callbacks.
// Calls are safe concurrently; compound read/modify/write operations are not
// transactions. Devices coordinate writers through their peer protocol.
// The runtime owns the capability lifetime. Shutdown invalidates it and closes
// remaining files after the model's Close method has stopped its workers.
type FileSystem interface {
	fs.FS
	OpenFile(name string, flag int, perm fs.FileMode) (File, error)
	MkdirAll(name string, perm fs.FileMode) error
	Rename(oldname, newname string) error
	Remove(name string) error
	Sync(name string) error
}

// LockedFileSystem coordinates local attachment workers initializing shared
// device state. The lock is released when the callback returns or its process
// exits. The callback may use FileSystem; neither it nor lock acquisition may
// run in register/IRQ callbacks. A lock file must never be removed or replaced.
type LockedFileSystem interface {
	FileSystem
	WithLock(context.Context, string, func() error) error
}

// File exposes portable file operations without a host pathname, descriptor,
// mmap, or concrete os.File. Close does not imply Sync. Calls after closing the
// file or its attachment return fs.ErrClosed. Open directories also implement
// fs.ReadDirFile so fs.ReadDir and fs.WalkDir work normally.
type File interface {
	fs.File
	io.Writer
	io.ReaderAt
	io.WriterAt
	io.Seeker
	Truncate(size int64) error
	Sync() error
}
