// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package udev

import (
	"context"
	"io"

	"github.com/NVIDIA/vmctl/internal/action"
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
}

var _ Client = (*Live)(nil)

func NewLive(stdout, stderr io.Writer) *Live {
	return &Live{stdout: stdout, stderr: stderr, runner: liveRunner{}}
}

func (c *Live) ReloadRules(ctx context.Context) error {
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	err := action.Do(ctx, "reload udev rules", func() error {
		return runner.Run(ctx, subprocess.Spec{
			Operation: "reload udev rules", Executable: "udevadm",
			Arguments: []string{"control", "--reload-rules"}, Stdout: c.stdout, Stderr: c.stderr,
		})
	})
	if err != nil {
		return &Error{Operation: OperationReloadRules, Cause: err}
	}
	return nil
}

func (c *Live) Settle(ctx context.Context) error {
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	err := runner.Run(ctx, subprocess.Spec{
		Operation: "wait for udev events", Executable: "udevadm",
		Arguments: []string{"settle", "--timeout=30"}, Stdout: c.stdout, Stderr: c.stderr,
	})
	if err != nil {
		return &Error{Operation: OperationSettle, Cause: err}
	}
	return nil
}
