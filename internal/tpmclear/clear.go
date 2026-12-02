// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package tpmclear owns durable pending TPM-clear requests and their application.
package tpmclear

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/clients/swtpm"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// PendingPath is the shared on-disk location used by lifecycle and snapshots.
func PendingPath(dir string) string { return dir + ".clear-pending" }

func syncParent(path string) (result error) {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, d.Close()) }()
	return d.Sync()
}

// StageClear records a request under the machine lifecycle claim.
func StageClear(dir string) (result error) {
	path := PendingPath(dir)
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	f, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if f != nil {
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return err
		}
	}
	return syncParent(path)
}

// ApplyPendingClear runs with exclusive ownership of the offline TPM state.
func ApplyPendingClear(ctx context.Context, dir string) error {
	return applyPendingClear(ctx, dir, defaultOperations())
}

type operations struct {
	clear      func(context.Context, string) error
	syncState  func(string) error
	syncParent func(string) error
	remove     func(string) error
}

func defaultOperations() operations {
	return operations{clear: swtpm.ClearOffline, syncState: syncTPMState, syncParent: syncParent, remove: os.Remove}
}

func applyPendingClear(ctx context.Context, dir string, ops operations) error {
	path := PendingPath(dir)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		// Absence may follow a previous unlink whose directory sync failed.
		// Confirm it is durable before the guest can create fresh TPM data.
		if err := ops.syncParent(path); err != nil {
			return clearDiagnostic("TPM clear request absence could not be synchronized", dir, "absent; persistence unconfirmed", err)
		}
		return nil
	} else if err != nil {
		return clearDiagnostic("pending TPM clear could not be inspected", dir, "unchanged", err)
	}
	if err := ops.clear(ctx, dir); err != nil {
		return clearDiagnostic("pending TPM clear could not be applied", dir, "retained for retry", err)
	}
	if err := ops.syncState(dir); err != nil {
		return clearDiagnostic("TPM clear succeeded but its state could not be synchronized", dir, "retained for retry", err)
	}
	if err := ops.remove(path); err != nil {
		return clearDiagnostic("TPM clear succeeded but its pending request could not be removed", dir, "retained for retry", err)
	}
	if err := ops.syncParent(path); err != nil {
		return clearDiagnostic("TPM clear succeeded but request removal could not be synchronized", dir, "removed; persistence unconfirmed", err)
	}
	return nil
}

func clearDiagnostic(summary, dir, pending string, cause error) error {
	code := diagnostic.CodeUnavailable
	hint := "resolve the reported problem and retry the machine's cold start"
	switch {
	case errors.Is(cause, context.DeadlineExceeded), errors.Is(cause, os.ErrDeadlineExceeded):
		code = diagnostic.CodeTimeout
		hint = "check host load and TPM emulator responsiveness, then retry the machine's cold start"
	case errors.Is(cause, os.ErrPermission):
		code = diagnostic.CodePermission
		hint = "check TPM state permissions and host security-policy denials, then retry the machine's cold start"
	case errors.Is(cause, exec.ErrNotFound):
		hint = "install swtpm on the host and retry the machine's cold start"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{
			{Label: "TPM state directory", Value: dir},
			{Label: "pending request", Value: pending},
			{Label: "reason", Value: cause.Error()},
		},
		Hint: hint, Cause: cause,
	}
}
