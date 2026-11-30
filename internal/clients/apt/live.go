// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package apt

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
	_, err := lookup("apt-get")
	if err == nil {
		return true, nil
	}
	sentinel := ErrFailure
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist),
		errors.Is(err, exec.ErrDot), errors.Is(err, fs.ErrPermission),
		errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR):
		sentinel = ErrOperationNotSupported
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.ENOMEM), errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		sentinel = ErrResourceExhausted
	case errors.Is(err, syscall.EIO), errors.Is(err, syscall.ESTALE):
		sentinel = ErrLocalResource
	}
	return false, &Error{Operation: OperationAvailable, Sentinel: sentinel, Cause: err}
}

func (c *Live) Update(ctx context.Context) error {
	return c.run(ctx, OperationUpdate, "update host package metadata", "update")
}

func (c *Live) Install(ctx context.Context, packages []string) error {
	arguments := append([]string{"install", "-y"}, packages...)
	return c.run(ctx, OperationInstall, "install host dependencies", arguments...)
}

func (c *Live) run(ctx context.Context, semantic Operation, operation string, arguments ...string) error {
	if err := ctx.Err(); err != nil {
		return &Error{Operation: semantic, Sentinel: ErrContextCanceled, Cause: err}
	}
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	err := action.Do(ctx, operation, func() error {
		return runner.Run(ctx, subprocess.Spec{
			Operation: operation, Executable: "apt-get", Arguments: arguments,
			Environment: []string{"DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}, Stdout: c.stdout, Stderr: c.stderr,
		})
	})
	if err != nil {
		var failure *subprocess.Failure
		if errors.As(err, &failure) && failure.ProcessSucceeded {
			return &Error{Operation: semantic, Started: true, Sentinel: ErrInformational, Cause: err}
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return &Error{Operation: semantic, Started: true, Sentinel: ErrContextCanceled, Cause: errors.Join(contextErr, err)}
		}
		if errors.As(err, &failure) && failure.ExitSignal != 0 {
			return &Error{
				Operation: semantic, Started: true, Sentinel: ErrRetry,
				Reason: "the apt-get process ended with " + failure.Err.Error(), Cause: err,
			}
		}
		switch {
		case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrDot),
			errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOEXEC), errors.Is(err, syscall.ELOOP),
			errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.ENOTDIR):
			return &Error{Operation: semantic, Sentinel: ErrOperationNotSupported, Cause: err}
		}
		invocation := internalerrors.ClassifyCLIInvocation(err)
		if invocation.Sentinel != nil {
			reason := ""
			if errors.Is(err, syscall.ETXTBSY) {
				reason = "the apt-get executable is temporarily busy"
			}
			return &Error{Operation: semantic, Sentinel: invocation.Sentinel, Traits: invocation.Traits, Reason: reason, Cause: err}
		}
		var output interface{ DebugOutput() string }
		if errors.As(err, &output) {
			if reason, sentinel := classifyOutput(output.DebugOutput()); sentinel != nil {
				return &Error{Operation: semantic, Started: true, Sentinel: sentinel, Reason: reason, Cause: fmt.Errorf("%s: %w", reason, err)}
			}
		}
		return &Error{Operation: semantic, Sentinel: ErrExternalToolFailure, Cause: err}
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
		case strings.Contains(line, "Could not get lock"), strings.Contains(line, "Unable to acquire the dpkg frontend lock"):
			return line, ErrRetry
		case strings.Contains(line, "Permission denied"), strings.Contains(line, "Operation not permitted"):
			return line, ErrPermissionDenied
		case strings.Contains(line, "Read-only file system"):
			return line, ErrOperationNotSupported
		case strings.Contains(line, "No space left on device"), strings.Contains(line, "Disk quota exceeded"):
			return line, ErrResourceExhausted
		case strings.Contains(line, "Input/output error"), strings.Contains(line, "Stale file handle"):
			return line, ErrLocalResource
		case strings.Contains(line, "dpkg was interrupted"), strings.Contains(line, "dpkg --configure -a"):
			return line, ErrPackageStateRecoveryRequired
		case strings.Contains(line, "Unable to locate package"), strings.Contains(line, "has no installation candidate"),
			strings.Contains(line, "Couldn't find any package by glob"), strings.Contains(line, "Couldn't find any package by regex"):
			return line, ErrOperationNotSupported
		case strings.Contains(line, "Unmet dependencies"), strings.Contains(line, "held broken packages"),
			strings.Contains(line, "pkgProblemResolver::Resolve generated breaks"),
			strings.Contains(line, "dependency problems - leaving unconfigured"), strings.Contains(line, "--fix-broken install"):
			return line, ErrDependencyResolution
		case strings.Contains(line, "does not have a Release file"), strings.Contains(line, "no longer has a Release file"),
			strings.Contains(line, "repository is not signed"), strings.Contains(line, "The repository") && strings.Contains(line, "is not signed"),
			strings.Contains(line, "The list of sources could not be read"), strings.Contains(line, "Malformed entry"),
			strings.Contains(line, "Conflicting values set for option Signed-By"), strings.Contains(line, "NO_PUBKEY"),
			strings.Contains(line, "EXPKEYSIG"), strings.Contains(line, "signatures couldn't be verified"):
			return line, ErrRepositoryConfiguration
		case strings.Contains(line, "Temporary failure resolving"), strings.Contains(line, "Could not resolve"),
			strings.Contains(line, "Network is unreachable"), strings.Contains(line, "Connection timed out"),
			strings.Contains(line, "Connection refused"), strings.Contains(line, "Failed to connect"),
			strings.Contains(line, "Could not connect"):
			return line, ErrNetworkUnavailable
		}
	}
	if firstDetail != "" {
		return firstDetail, ErrExternalToolFailure
	}
	return "", nil
}
