// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const (
	SocketName = "daemon.sock"
	LockName   = "daemon.lock"
)

func RuntimeSocketPath() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "vm daemon runtime directory is unavailable",
			Fields: []diagnostic.Field{{Label: "environment variable", Value: "XDG_RUNTIME_DIR"}},
			Hint:   "run vm from a logged-in user session with a user service manager",
		}
	}
	if !filepath.IsAbs(base) {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "vm daemon runtime directory is unsafe",
			Fields: []diagnostic.Field{{Label: "received path", Value: base}, {Label: "expected", Value: "an absolute XDG_RUNTIME_DIR path owned only by the current user"}},
		}
	}
	return filepath.Join(base, "vm", SocketName), nil
}

func prepareRuntimeDirectory(ctx context.Context, socketPath string, uid int) error {
	directory := filepath.Dir(socketPath)
	if !filepath.IsAbs(directory) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon socket path is unsafe", Fields: []diagnostic.Field{{Label: "received path", Value: socketPath}, {Label: "expected", Value: "an absolute path in an owner-only directory"}}}
	}
	parent := filepath.Dir(directory)
	if err := validatePrivateDirectory(parent, uid); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon runtime parent is unsafe", Fields: []diagnostic.Field{{Label: "expected path", Value: parent}, {Label: "expected permissions", Value: "owned by the current user and inaccessible to other users"}}, Hint: "use the user session's XDG_RUNTIME_DIR", Cause: err}
	}
	err := action.Do(ctx, "create vm daemon runtime directory", func() error {
		return os.Mkdir(directory, 0o700)
	})
	if err != nil && !errors.Is(err, os.ErrExist) {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon runtime directory cannot be created", Fields: []diagnostic.Field{{Label: "expected path", Value: directory}}, Cause: err}
	}
	if err := validatePrivateDirectory(directory, uid); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon runtime directory is unsafe", Fields: []diagnostic.Field{{Label: "expected path", Value: directory}, {Label: "expected permissions", Value: "0700 and owned by the current user"}}, Hint: "repair the runtime directory ownership and permissions before retrying", Cause: err}
	}
	return nil
}

func validatePrivateDirectory(path string, uid int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return syscall.ENOTDIR
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != uid {
		return syscall.EPERM
	}
	if info.Mode().Perm()&0o077 != 0 {
		return syscall.EACCES
	}
	return nil
}
