// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

const serialLogName = "serial.log"
const serialSocketName = "console.sock"

// OpenSerial opens the managed guest serial log relative to a validated
// owner-only runtime directory. O_NOFOLLOW prevents replacement with a
// symbolic link between validation and open.
func (c *Live) OpenSerial(target Target) (io.ReadCloser, error) {
	directory, directoryPath, err := c.openExistingMachineRuntimeDirectory(target.ID, target.Runtime.Generation)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(directoryPath, serialLogName)
	fd, err := unix.Openat(int(directory.Fd()), serialLogName, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console log", Path: path, Cause: err}
		found, exists, typeErr := runtimePathTypeAt(int(directory.Fd()), serialLogName)
		if typeErr != nil {
			return nil, errors.Join(primary, runtimeValidationError(path, "serial console log type cannot be inspected", typeErr), directory.Close())
		}
		if exists && found != "regular file" {
			primary.Reason = "expected a regular file; found " + found
			primary.Cause = ErrUnsafeRuntimeDirectory
		}
		return nil, errors.Join(primary, directory.Close())
	}
	file := os.NewFile(uintptr(fd), path)
	if err := directory.Close(); err != nil {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console log", Path: path, Cause: err}
		return nil, errors.Join(primary, file.Close())
	}
	info, err := file.Stat()
	if err != nil {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console log", Path: path, Cause: err}
		return nil, errors.Join(primary, file.Close())
	}
	if !info.Mode().IsRegular() {
		primary := &PathError{
			Operation: PathOpenRuntimeArtifact, Artifact: "serial console log", Path: path,
			Reason: fmt.Sprintf("expected a regular file; found %s", fileType(info)), Cause: ErrUnsafeRuntimeDirectory,
		}
		return nil, errors.Join(primary, file.Close())
	}
	return file, nil
}

// ConnectSerial opens the managed two-way guest serial console after
// validating its owner-only runtime directory and socket type.
func (c *Live) ConnectSerial(ctx context.Context, target Target) (io.ReadWriteCloser, error) {
	directory, directoryPath, err := c.openExistingMachineRuntimeDirectory(target.ID, target.Runtime.Generation)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(directoryPath, serialSocketName)
	found, exists, typeErr := runtimePathTypeAt(int(directory.Fd()), serialSocketName)
	if typeErr != nil {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console socket", Path: path, Cause: typeErr}
		return nil, errors.Join(primary, directory.Close())
	}
	if !exists {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console socket", Path: path, Cause: os.ErrNotExist}
		return nil, errors.Join(primary, directory.Close())
	}
	if found != "socket" {
		primary := &PathError{
			Operation: PathOpenRuntimeArtifact, Artifact: "serial console socket", Path: path,
			Reason: fmt.Sprintf("expected a socket; found %s", found), Cause: ErrUnsafeRuntimeDirectory,
		}
		return nil, errors.Join(primary, directory.Close())
	}
	lease, err := acquireConsoleLease(directory, directoryPath)
	if err != nil {
		return nil, errors.Join(err, directory.Close())
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console socket", Path: path, Cause: err}
		return nil, errors.Join(primary, directory.Close(), lease.Close())
	}
	if err := directory.Close(); err != nil {
		primary := &PathError{Operation: PathOpenRuntimeArtifact, Artifact: "serial console socket", Path: path, Cause: err}
		return nil, errors.Join(primary, connection.Close(), lease.Close())
	}
	return &serialConnection{ReadWriteCloser: connection, lease: lease}, nil
}

func fileType(info os.FileInfo) string {
	switch {
	case info.IsDir():
		return "directory"
	case info.Mode()&os.ModeSymlink != 0:
		return "symbolic link"
	case info.Mode()&os.ModeSocket != 0:
		return "socket"
	default:
		return "special file"
	}
}

// Advisory leases are shared by CLI and device clients across application
// runtimes. Never unlink the lock: a new inode would permit a second owner.
func acquireConsoleLease(directory *os.File, path string) (*os.File, error) {
	fd, err := unix.Openat(int(directory.Fd()), "console.lease", unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "serial console lease cannot be opened", Cause: err}
	}
	file := os.NewFile(uintptr(fd), filepath.Join(path, "console.lease"))
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, errors.Join(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "serial console lease cannot be inspected", Cause: err}, file.Close())
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 || stat.Mode&0077 != 0 { // #nosec G115 -- Linux user IDs are unsigned 32-bit values supplied by the OS.
		return nil, errors.Join(&diagnostic.Error{Code: diagnostic.CodePermission, Summary: "serial console lease is not an owner-only regular file"}, file.Close())
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		code, summary := diagnostic.CodeUnavailable, "serial console lease cannot be acquired"
		if errors.Is(err, unix.EWOULDBLOCK) {
			code, summary = diagnostic.CodeConflict, "serial console is already in use"
		}
		return nil, errors.Join(&diagnostic.Error{Code: code, Summary: summary, Cause: err}, file.Close())
	}
	return file, nil
}

type serialConnection struct {
	io.ReadWriteCloser
	lease *os.File
	once  sync.Once
	err   error
}

func (c *serialConnection) Close() error {
	c.once.Do(func() { c.err = errors.Join(c.ReadWriteCloser.Close(), c.lease.Close()) })
	return c.err
}
