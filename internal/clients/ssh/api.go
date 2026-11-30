// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package ssh isolates OpenSSH client behavior behind a semantic interface.
// Callers describe a VM session; only this package constructs SSH and
// ProxyCommand arguments or interprets local process exit state.
package ssh

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type Client interface {
	Open(context.Context, SessionRequest) error
	Run(context.Context, SessionRequest) (Result, error)
}

type SessionRequest struct {
	VMExecutable string
	IdentityPath string
	// KnownHostsPath, when set, is the only file of trusted guest host keys and
	// the session requires a matching key. Empty keeps host keys unverified.
	KnownHostsPath string
	MachineID      string
	VsockCID       uint32
	User           string
	Command        []string
}

type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

type Operation string

const (
	OperationOpen Operation = "ssh.open"
	OperationRun  Operation = "ssh.run"
)

var ErrNotInstalled = errors.New("SSH client is not installed")

type StartError struct {
	Executable string
	Missing    bool
	Cause      error
}

func (e *StartError) Error() string { return fmt.Sprintf("start %s: %v", e.Executable, e.Cause) }
func (e *StartError) Unwrap() error { return e.Cause }
func (e *StartError) Is(target error) bool {
	return target == ErrNotInstalled && e.Missing || errors.Is(e.Cause, target)
}

type ExitError struct {
	Code  int
	Cause error
}

func (e *ExitError) Error() string { return fmt.Sprintf("SSH exited with status %d", e.Code) }
func (e *ExitError) Unwrap() error { return e.Cause }
func (e *ExitError) ExitCode() int { return e.Code }

type Action struct {
	Sequence  int
	Operation Operation
	Request   SessionRequest
	At        time.Time
}
