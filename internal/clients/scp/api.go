// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package scp isolates OpenSSH file-copy behavior behind a semantic interface.
// Callers describe one local-to-VM or VM-to-local transfer; only this package
// constructs scp and ProxyCommand arguments or interprets local process state.
package scp

import (
	"context"
	"errors"
	"fmt"
)

type Direction uint8

const (
	ToMachine Direction = iota + 1
	FromMachine

	CopyAction = "copy files between host and guest"
)

type Request struct {
	VMExecutable string
	IdentityPath string
	// KnownHostsPath, when set, is the only file of trusted guest host keys and
	// the copy requires a matching key. Empty keeps host keys unverified.
	KnownHostsPath string
	MachineID      string
	VsockCID       uint32
	User           string
	LocalPath      string
	GuestPath      string
	Direction      Direction
}

type Client interface {
	Copy(context.Context, Request) error
}

var ErrNotInstalled = errors.New("SCP client is not installed")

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

func (e *ExitError) Error() string { return fmt.Sprintf("SCP exited with status %d", e.Code) }
func (e *ExitError) Unwrap() error { return e.Cause }
func (e *ExitError) ExitCode() int { return e.Code }
