// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package nativeqemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

type Builder interface {
	Build(context.Context, string, string) error
	Verify(context.Context, string) error
}

type Installer struct {
	NoActivate bool
	Root       string
	Builder    Builder
}

// Install publishes only fully built and verified runtimes. Old versions stay
// available to running QEMUs; a failed build never changes the current symlink.
func (i Installer) Install(ctx context.Context) (returnErr error) {
	root := i.Root
	if root == "" {
		root = Root
	}
	if err := os.MkdirAll(root, 0755); err != nil { // #nosec G301 -- root installs shared, non-secret emulators that unprivileged VM owners must traverse
		return installError("native QEMU installation directory could not be created", root, err)
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return installError("native QEMU installation directory could not be opened", root, err)
	}
	defer func() {
		if err := directory.Close(); err != nil {
			returnErr = errors.Join(returnErr, installError("native QEMU installation directory could not be closed", root, err))
		}
	}()
	lock, err := directory.OpenFile(".install.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return installError("native QEMU installation could not be locked", root, err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			returnErr = errors.Join(returnErr, installError("native QEMU installation lock could not be closed", root, err))
		}
	}()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return installError("native QEMU installation could not be locked", root, err)
		}
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "native QEMU installation could not be locked", Fields: []diagnostic.Field{{Label: "installation directory", Value: root}}, Hint: "wait for the other host setup command to finish, then retry", Cause: err}
	}
	defer func() {
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
			returnErr = errors.Join(returnErr, installError("native QEMU installation lock could not be released", root, err))
		}
	}()
	if err := ctx.Err(); err != nil {
		return installError("native QEMU installation was canceled", root, err)
	}
	builder := i.Builder
	if builder == nil {
		builder = native.Builder{}
	}
	buildID := native.BuildID()
	if identified, ok := builder.(interface{ BuildID() string }); ok {
		buildID = identified.BuildID()
	}
	prefix := filepath.Join(root, buildID)
	if _, err := os.Lstat(prefix); err == nil {
		if _, err := ValidateDirectory(ctx, prefix, buildID); err != nil {
			return err
		}
		if err := builder.Verify(ctx, prefix); err != nil {
			return err
		}
		if i.NoActivate {
			return nil
		}
		return publish(root, prefix)
	} else if !errors.Is(err, os.ErrNotExist) {
		return installError("native QEMU installation could not be inspected", prefix, err)
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return installError("native QEMU staging directory could not be created", root, err)
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			returnErr = errors.Join(returnErr, installError("native QEMU staging directory could not be removed", staging, err))
		}
	}()
	if err := builder.Build(ctx, prefix, staging); err != nil {
		return err
	}
	prepared := filepath.Join(staging, prefix)
	if err := WriteManifest(ctx, prepared, buildID, native.QEMUVersion); err != nil {
		return err
	}
	if err := builder.Verify(ctx, prepared); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return installError("native QEMU installation was canceled", root, err)
	}
	if err := os.Rename(prepared, prefix); err != nil {
		return installError("native QEMU build could not be installed", prefix, err)
	}
	if i.NoActivate {
		return nil
	}
	return publish(root, prefix)
}

func publish(root, prefix string) (returnErr error) {
	// Use a private temporary directory so concurrent or stale names cannot
	// redirect the rename. Rename changes the active version atomically.
	stage, err := os.MkdirTemp(root, ".activate-")
	if err != nil {
		return installError("native QEMU activation could not be prepared", root, err)
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			returnErr = errors.Join(returnErr, installError("native QEMU activation directory could not be removed", stage, err))
		}
	}()
	link := filepath.Join(stage, "current")
	if err := os.Symlink(filepath.Base(prefix), link); err != nil {
		return installError("native QEMU activation could not be prepared", link, err)
	}
	if err := os.Rename(link, filepath.Join(root, "current")); err != nil {
		return installError("native QEMU could not be activated", root, err)
	}
	return nil
}
