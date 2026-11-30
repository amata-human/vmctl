// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"context"
	"errors"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type outputRunner interface {
	Output(context.Context, subprocess.Spec) ([]byte, error)
}

type managedRunner struct{}

func (managedRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	return subprocess.Output(ctx, spec)
}

// Live invokes one configured virsh-compatible executable.
type Live struct {
	executable string
	runner     outputRunner
}

var _ Client = (*Live)(nil)

// NewLive returns a live virsh-compatible command client.
func NewLive(executable string) *Live {
	return &Live{executable: executable, runner: managedRunner{}}
}

// Run invokes the configured executable with an argv vector and returns stdout.
func (c *Live) Run(ctx context.Context, arguments ...string) ([]byte, error) {
	output, err := action.DoValue(ctx, "run virsh command", func() ([]byte, error) {
		return c.commandRunner().Output(ctx, subprocess.Spec{
			Operation:  "run virsh command",
			Executable: c.executable,
			Arguments:  arguments,
		})
	})
	if err != nil {
		code := diagnostic.CodeUnavailable
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = diagnostic.CodeTimeout
		}
		return nil, &diagnostic.Error{
			Code:    code,
			Summary: "virsh-compatible command failed",
			Fields:  []diagnostic.Field{{Label: "executable", Value: c.executable}},
			Cause:   err,
		}
	}
	return output, nil
}

func (c *Live) commandRunner() outputRunner {
	if c.runner == nil {
		c.runner = managedRunner{}
	}
	return c.runner
}
