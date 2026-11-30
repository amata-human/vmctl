// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package rpm

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"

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
	executable string
	stdout     io.Writer
	stderr     io.Writer
	runner     commandRunner
	lookPath   func(string) (string, error)
}

var _ Client = (*Live)(nil)
var _ RepositoryClient = (*Live)(nil)

func NewLive(executable string, stdout, stderr io.Writer) *Live {
	return &Live{executable: executable, stdout: stdout, stderr: stderr, runner: liveRunner{}, lookPath: exec.LookPath}
}

func (c *Live) Available() (bool, error) {
	lookup := c.lookPath
	if lookup == nil {
		lookup = exec.LookPath
	}
	_, err := lookup(c.executable)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return false, nil
	}
	return false, &Error{Executable: c.executable, Operation: "locate", Cause: err}
}

func (c *Live) Update(ctx context.Context) error {
	arguments := []string{"makecache"}
	if c.executable == "dnf" {
		arguments = append(arguments, "--refresh")
	}
	return c.run(ctx, "update package metadata", arguments...)
}

func (c *Live) Install(ctx context.Context, packages []string) error {
	arguments := append([]string{"install", "-y"}, packages...)
	return c.run(ctx, "install host dependencies", arguments...)
}

func (c *Live) CRBStatus(ctx context.Context) (bool, bool, error) {
	output, err := c.output(ctx, "inspect CRB repository", "repolist", "--all", "-v")
	if err != nil {
		return false, false, err
	}
	var repoID string
	for _, line := range strings.Split(string(output), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "Repo-id":
			repoID = strings.TrimSpace(value)
		case "Repo-status":
			if repoID == "crb" {
				return true, strings.EqualFold(strings.TrimSpace(value), "enabled"), nil
			}
			repoID = ""
		}
	}
	return false, false, nil
}

func (c *Live) EnableCRB(ctx context.Context) error {
	return c.run(ctx, "enable CRB repository", "config-manager", "--set-enabled", "crb")
}

func (c *Live) output(ctx context.Context, operation string, arguments ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, &Error{Executable: c.executable, Operation: operation, Cause: err}
	}
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	result, err := runner.Output(ctx, subprocess.Spec{Operation: operation, Executable: c.executable, Arguments: arguments, Stderr: c.stderr})
	if err != nil {
		return nil, &Error{Executable: c.executable, Operation: operation, Cause: err}
	}
	return result, nil
}

func (c *Live) run(ctx context.Context, operation string, arguments ...string) error {
	if err := ctx.Err(); err != nil {
		return &Error{Executable: c.executable, Operation: operation, Cause: err}
	}
	runner := c.runner
	if runner == nil {
		runner = liveRunner{}
	}
	if err := runner.Run(ctx, subprocess.Spec{
		Operation: operation, Executable: c.executable, Arguments: arguments,
		Stdout: c.stdout, Stderr: c.stderr,
	}); err != nil {
		return &Error{Executable: c.executable, Operation: operation, Cause: err}
	}
	return nil
}
