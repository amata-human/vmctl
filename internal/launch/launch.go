// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package launch starts independently daemonizing programs. Tool adapters own
// their argv and readiness protocols; this package owns invocation and durable
// process identity. The caller owns retry policy and runtime reconciliation.
package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

// Spec describes a native daemon launch, not a foreground command to supervise.
// The program must detach itself before its launcher exits (for example QEMU's
// -daemonize). No shell or service manager is introduced. ExtraFiles are passed
// only to the launcher. Cancellation bounds startup, not the daemon's lifetime.
// IdentityPath and PIDFile may both be omitted when the caller already owns a
// durable identity protocol, as QEMU does.
type Spec struct {
	Operation    string
	Executable   string
	Directory    string
	Arguments    []string
	ExtraFiles   []*os.File
	PIDFile      string
	IdentityPath string
	// Run, when set, replaces the native invocation for an adapter that routes
	// its launcher through its own runner. It must return only after the
	// daemon has published PIDFile. Its error is returned unchanged.
	Run func(context.Context) error
}

// Launch waits for native daemonization to complete. When requested, it records
// PID, process start time, and host boot ID before reporting success.
func Launch(ctx context.Context, spec Spec) (returnErr error) {
	if (spec.PIDFile == "") != (spec.IdentityPath == "") {
		return failure("validate process launch", spec.IdentityPath, errors.New("PID file and identity path must be supplied together"))
	}
	if spec.IdentityPath == "" {
		return run(ctx, spec)
	}
	if !filepath.IsAbs(spec.PIDFile) || !filepath.IsAbs(spec.IdentityPath) || filepath.Dir(spec.PIDFile) != filepath.Dir(spec.IdentityPath) {
		return failure("validate process launch", spec.IdentityPath, errors.New("PID file and identity path must be absolute paths in the same runtime directory"))
	}
	unlock, err := lock(spec.IdentityPath)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, unlock()) }()
	running, err := running(spec.IdentityPath)
	if err != nil {
		return err
	}
	if running {
		return failure("launch process", spec.IdentityPath, errors.New("recorded process is already running"))
	}
	if err := ValidateExisting(spec.IdentityPath, spec.PIDFile); err != nil {
		return err
	}
	if err := removePID(spec.PIDFile); err != nil {
		return err
	}
	if runErr := run(ctx, spec); runErr != nil {
		// A launcher can fail after publishing a daemon PID. This file was
		// cleared under the launch lock, so it belongs to this attempt.
		identity, inspectErr := readPID(spec.PIDFile)
		if errors.Is(inspectErr, os.ErrNotExist) {
			return runErr
		}
		if inspectErr != nil {
			return errors.Join(runErr, failure("inspect failed launch", spec.PIDFile, inspectErr))
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*stopTimeout)
		defer cancel()
		return errors.Join(runErr, stopIdentity(cleanupCtx, identity, spec.IdentityPath))
	}
	identity, err := readPID(spec.PIDFile)
	if err != nil {
		return failure("inspect launched process", spec.PIDFile, err)
	}
	if !identity.Complete() || identity.State == 'Z' || identity.State == 'X' {
		return failure("inspect launched process", spec.PIDFile, errors.New("daemon exited before its identity could be recorded"))
	}
	if err := save(spec.IdentityPath, identity); err != nil {
		// The identity was observed from this launch, so failed publication must
		// clean up that exact process rather than leave an unowned daemon.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*stopTimeout)
		defer cancel()
		return errors.Join(err, stopIdentity(cleanupCtx, identity, spec.IdentityPath))
	}
	return nil
}

func run(ctx context.Context, spec Spec) error {
	if spec.Run != nil {
		return spec.Run(ctx)
	}
	if err := subprocess.Run(ctx, subprocess.Spec{Operation: spec.Operation, Executable: spec.Executable, Directory: spec.Directory, Arguments: spec.Arguments, ExtraFiles: spec.ExtraFiles}); err != nil {
		return failure("launch process", spec.Executable, err)
	}
	return nil
}

func failure(operation, path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "managed process operation failed", Fields: []diagnostic.Field{{Label: "operation", Value: operation}, {Label: "process path", Value: path}}, Cause: cause}
}
