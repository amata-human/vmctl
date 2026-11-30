// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package systemd

import (
	"context"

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
	runner commandRunner
}

var _ Client = (*Live)(nil)

func NewLive() *Live {
	return &Live{runner: liveRunner{}}
}

func (c *Live) ReloadUser(ctx context.Context) error {
	if err := action.Do(ctx, "reload user service manager", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "reload user service manager", Executable: "systemctl",
			Arguments: []string{"--user", "--quiet", "daemon-reload"},
		})
	}); err != nil {
		return &Error{Operation: OperationReloadUser, Cause: err}
	}
	return nil
}

func (c *Live) EnableUser(ctx context.Context, unit string) error {
	if err := action.Do(ctx, "enable user service", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "enable user service", Executable: "systemctl",
			Arguments: []string{"--user", "--quiet", "enable", unit},
		})
	}); err != nil {
		return &Error{Operation: OperationEnableUser, Unit: unit, Cause: err}
	}
	return nil
}

func (c *Live) RestartUser(ctx context.Context, unit string) error {
	if err := action.Do(ctx, "restart user service", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "restart user service", Executable: "systemctl",
			Arguments: []string{"--user", "--quiet", "restart", unit},
		})
	}); err != nil {
		return &Error{Operation: OperationRestartUser, Unit: unit, Cause: err}
	}
	return nil
}

func (c *Live) DisableUserNow(ctx context.Context, unit string) error {
	if err := action.Do(ctx, "disable and stop user service", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "disable user service", Executable: "systemctl",
			Arguments: []string{"--user", "--quiet", "disable", "--now", unit},
		})
	}); err != nil {
		return &Error{Operation: OperationDisableUser, Unit: unit, Cause: err}
	}
	return nil
}

func (c *Live) commandRunner() commandRunner {
	if c.runner == nil {
		c.runner = liveRunner{}
	}
	return c.runner
}
