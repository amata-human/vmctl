// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package apparmor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"strings"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/action"
	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}

type Live struct {
	stdout, stderr io.Writer
	runner         commandRunner
	lookPath       func(string) (string, error)
}

var _ Client = (*Live)(nil)

func NewLive(stdout, stderr io.Writer) *Live {
	return &Live{stdout: stdout, stderr: stderr, runner: liveRunner{}, lookPath: exec.LookPath}
}

func (c *Live) Available() (bool, error) {
	lookup := c.lookPath
	if lookup == nil {
		lookup = exec.LookPath
	}
	_, err := lookup("apparmor_parser")
	if err == nil {
		return true, nil
	}
	sentinel := ErrFailure
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		sentinel = ErrExecutableNotFound
	case errors.Is(err, exec.ErrDot), errors.Is(err, fs.ErrPermission),
		errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR):
		sentinel = ErrInvalidInstallation
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.ENOMEM), errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		sentinel = ErrResourceExhausted
	case errors.Is(err, syscall.EIO), errors.Is(err, syscall.ESTALE):
		sentinel = ErrLocalResource
	}
	return false, &Error{Operation: OperationAvailable, Sentinel: sentinel, Cause: err}
}

func (c *Live) Reload(ctx context.Context, profile string) error {
	if err := ctx.Err(); err != nil {
		return &Error{Operation: OperationReload, Sentinel: ErrContextCanceled, Cause: err}
	}
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	err := action.Do(ctx, "reload AppArmor profile", func() error {
		return runner.Run(ctx, subprocess.Spec{
			Operation: "reload AppArmor profile", Executable: "apparmor_parser",
			Arguments: []string{"-r", profile}, Environment: []string{"LC_ALL=C"}, Stdout: c.stdout, Stderr: c.stderr,
		})
	})
	if err != nil {
		var failure *subprocess.Failure
		if errors.As(err, &failure) && failure.ProcessSucceeded {
			return &Error{Operation: OperationReload, Started: true, Sentinel: ErrInformational, Cause: err}
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return &Error{Operation: OperationReload, Started: true, Sentinel: ErrContextCanceled, Cause: errors.Join(contextErr, err)}
		}
		sentinel := ErrFailure
		if errors.As(err, &failure) && failure.ExitSignal != 0 {
			return &Error{
				Operation: OperationReload, Started: true, Sentinel: ErrRetry,
				Reason: "the apparmor_parser process ended with " + failure.Err.Error(), Cause: err,
			}
		}
		invocation := internalerrors.ClassifyCLIInvocation(err)
		var traits []error
		reason := ""
		switch {
		case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrDot),
			errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOEXEC), errors.Is(err, syscall.ELOOP),
			errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR):
			sentinel = ErrInvalidInstallation
		case invocation.Sentinel != nil:
			sentinel = invocation.Sentinel
			traits = invocation.Traits
			if errors.Is(err, syscall.ETXTBSY) {
				reason = "the apparmor_parser executable is temporarily busy"
			}
		default:
			var output interface{ DebugOutput() string }
			if errors.As(err, &output) {
				if detail, classified := classifyOutput(output.DebugOutput()); classified != nil {
					sentinel = classified
					err = fmt.Errorf("%s: %w", detail, err)
				}
			}
		}
		return &Error{Operation: OperationReload, Sentinel: sentinel, Traits: traits, Reason: reason, Cause: err}
	}
	return nil
}

func classifyOutput(output string) (string, error) {
	firstDetail := ""
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if firstDetail == "" {
			firstDetail = line
		}
		switch {
		case strings.Contains(line, "Permission denied"), strings.Contains(line, "Operation not permitted"):
			return line, ErrPermissionDenied
		case strings.Contains(line, "Operation not supported"):
			return line, ErrOperationNotSupported
		case strings.Contains(line, "No space left on device"), strings.Contains(line, "Disk quota exceeded"):
			return line, ErrResourceExhausted
		case strings.Contains(line, "Input/output error"), strings.Contains(line, "Stale file handle"):
			return line, ErrLocalResource
		}
	}
	if firstDetail != "" {
		return firstDetail, ErrFailure
	}
	return "", nil
}
