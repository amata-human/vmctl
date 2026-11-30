// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dpuovs

import (
	"context"
	"errors"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

var allowedExecutables = map[string]struct{}{
	"bridge":    {},
	"ip":        {},
	"ovs-ofctl": {},
	"ovs-vsctl": {},
}

type outputRunner interface {
	Output(context.Context, subprocess.Spec) ([]byte, error)
}

type managedRunner struct{}

func (managedRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	return subprocess.Output(ctx, spec)
}

// Live invokes the audited OVS and ip command boundaries.
type Live struct {
	runner outputRunner
}

var _ Client = (*Live)(nil)

// NewLive returns a live DPU OVS client.
func NewLive() *Live {
	return &Live{runner: managedRunner{}}
}

// Run invokes an allowlisted executable with an argv vector and returns stdout.
func (c *Live) Run(ctx context.Context, executable string, arguments ...string) (string, error) {
	if _, allowed := allowedExecutables[executable]; !allowed {
		return "", &diagnostic.Error{
			Code:    diagnostic.CodeInvalidInput,
			Summary: "DPU dataplane command is not allowed",
			Fields:  []diagnostic.Field{{Label: "executable", Value: executable}},
		}
	}
	output, err := c.commandRunner().Output(ctx, subprocess.Spec{
		Operation:  "run DPU dataplane command",
		Executable: executable,
		Arguments:  arguments,
	})
	if err != nil {
		code := diagnostic.CodeUnavailable
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = diagnostic.CodeTimeout
		}
		return "", &diagnostic.Error{
			Code:    code,
			Summary: "DPU dataplane command failed",
			Fields:  []diagnostic.Field{{Label: "executable", Value: executable}},
			Cause:   err,
		}
	}
	return string(output), nil
}

func (c *Live) commandRunner() outputRunner {
	if c.runner == nil {
		c.runner = managedRunner{}
	}
	return c.runner
}
