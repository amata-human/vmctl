// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package acl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/action"
	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
	Output(context.Context, subprocess.Spec) ([]byte, error)
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}

func (liveRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	return subprocess.Output(ctx, spec)
}

type Live struct {
	stdout, stderr io.Writer
	runner         commandRunner
}

var _ Client = (*Live)(nil)

func NewLive(stdout, stderr io.Writer) *Live {
	return &Live{stdout: stdout, stderr: stderr, runner: liveRunner{}}
}

func (c *Live) GrantReadWrite(ctx context.Context, userID int, paths []string) error {
	if err := ctx.Err(); err != nil {
		return &Error{Operation: OperationGrantReadWrite, Sentinel: ErrContextCanceled, Cause: err}
	}
	arguments := append([]string{"-m", fmt.Sprintf("u:%d:rw", userID)}, paths...)
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	err := action.Do(ctx, "grant VM device access", func() error {
		return runner.Run(ctx, subprocess.Spec{
			Operation: "grant VM device access", Executable: "setfacl", Arguments: arguments,
			Environment: []string{"LC_ALL=C"}, Stdout: c.stdout, Stderr: c.stderr,
		})
	})
	if err != nil {
		var failure *subprocess.Failure
		if errors.As(err, &failure) && failure.ProcessSucceeded {
			return &Error{Operation: OperationGrantReadWrite, Started: true, Sentinel: ErrInformational, Cause: err}
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return &Error{Operation: OperationGrantReadWrite, Started: true, Sentinel: ErrContextCanceled, Cause: errors.Join(contextErr, err)}
		}
		if failure != nil && failure.ExitSignal != 0 {
			return &Error{
				Operation: OperationGrantReadWrite, Started: true, Sentinel: ErrRetry,
				Reason: "the setfacl process ended with " + failure.Err.Error(), Cause: err,
			}
		}
		sentinel := ErrFailure
		var traits []error
		reason := ""
		invocation := internalerrors.ClassifyCLIInvocation(err)
		switch {
		case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
			sentinel = ErrExecutableNotFound
		case errors.Is(err, exec.ErrDot), errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOEXEC),
			errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR):
			sentinel = ErrInvalidInstallation
		case invocation.Sentinel != nil:
			sentinel = invocation.Sentinel
			traits = invocation.Traits
			if errors.Is(err, syscall.ETXTBSY) {
				reason = "the setfacl executable is temporarily busy"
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
		return &Error{Operation: OperationGrantReadWrite, Sentinel: sentinel, Traits: traits, Reason: reason, Cause: err}
	}
	for _, path := range paths {
		if err := c.verifyReadWrite(ctx, runner, userID, path); err != nil {
			return err
		}
	}
	return nil
}

func (c *Live) verifyReadWrite(ctx context.Context, runner commandRunner, userID int, path string) error {
	output, err := runner.Output(ctx, subprocess.Spec{
		Operation: "verify VM device access", Executable: "getfacl",
		Arguments:   []string{"--absolute-names", "--numeric", "--omit-header", path},
		Environment: []string{"LC_ALL=C"}, Stderr: c.stderr,
	})
	if err != nil {
		sentinel := ErrFailure
		var traits []error
		reason := ""
		if contextErr := ctx.Err(); contextErr != nil {
			return &Error{Operation: OperationVerifyReadWrite, Started: true, Sentinel: ErrContextCanceled, Cause: errors.Join(contextErr, err)}
		}
		invocation := internalerrors.ClassifyCLIInvocation(err)
		switch {
		case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
			sentinel = ErrExecutableNotFound
		case errors.Is(err, exec.ErrDot), errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOEXEC),
			errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR):
			sentinel = ErrInvalidInstallation
		case invocation.Sentinel != nil:
			sentinel = invocation.Sentinel
			traits = invocation.Traits
			if errors.Is(err, syscall.ETXTBSY) {
				reason = "the getfacl executable is temporarily busy"
			}
		default:
			var captured interface{ DebugOutput() string }
			if errors.As(err, &captured) {
				if detail, classified := classifyOutput(captured.DebugOutput()); classified != nil {
					sentinel = classified
					err = fmt.Errorf("%s: %w", detail, err)
				}
			}
		}
		return &Error{Operation: OperationVerifyReadWrite, Started: true, Sentinel: sentinel, Traits: traits, Reason: reason, Cause: err}
	}
	if !grantsReadWrite(output, userID) {
		cause := fmt.Errorf("ACL does not grant effective read-write access to user %d on %s", userID, path)
		return &Error{Operation: OperationVerifyReadWrite, Started: true, Sentinel: ErrVerificationFailed, Cause: cause}
	}
	return nil
}

func grantsReadWrite(output []byte, userID int) bool {
	target := strconv.Itoa(userID)
	userReadWrite := false
	maskReadWrite := false
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) != 3 {
			continue
		}
		permissions := strings.Fields(fields[2])
		if len(permissions) == 0 {
			continue
		}
		readWrite := strings.ContainsRune(permissions[0], 'r') && strings.ContainsRune(permissions[0], 'w')
		switch {
		case fields[0] == "user" && fields[1] == target:
			userReadWrite = readWrite
		case fields[0] == "mask" && fields[1] == "":
			maskReadWrite = readWrite
		}
	}
	return userReadWrite && maskReadWrite
}

func classifyOutput(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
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
	return "", nil
}
