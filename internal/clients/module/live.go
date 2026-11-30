// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package module

import (
	"context"
	"errors"
	"io"
	"os/exec"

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
	_, err := lookup("modprobe")
	if errors.Is(err, exec.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (c *Live) Load(ctx context.Context, name string) error {
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	err := action.Do(ctx, "load kernel module", func() error {
		return runner.Run(ctx, subprocess.Spec{
			Operation: "load kernel module", Executable: "modprobe", Arguments: []string{name},
			Stdout: c.stdout, Stderr: c.stderr,
		})
	})
	if err != nil {
		return &Error{Operation: OperationLoad, Cause: err}
	}
	return nil
}
