// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func (c *CLI) daemonApplicationService() app.DaemonService {
	return c.application.Daemon
}

func (c *CLI) setupDaemon(ctx context.Context, args []string, uninstall bool) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm setup", args, "vm setup [--uninstall]"))
	}
	service := c.daemonApplicationService()
	if uninstall {
		if service.Uninstall == nil {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon setup is unavailable"})
		}
		response, err := service.Uninstall(ctx, app.UninstallDaemonRequest{})
		if err != nil {
			return c.fail(err)
		}
		c.printStdoutRaw(response.Result.String())
		return 0
	}
	if service.Install == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon setup is unavailable"})
	}
	response, err := service.Install(ctx, app.InstallDaemonRequest{})
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutRaw(response.Result.String())
	return 0
}

func (c *CLI) daemon(ctx context.Context, args []string, commandOnly bool) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm daemon", args, "vm daemon"))
	}
	service := c.daemonApplicationService()
	if commandOnly {
		if service.ServeCommands == nil {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "command-only vm daemon runtime is unavailable"})
		}
		if _, err := service.ServeCommands(ctx, app.ServeDaemonRequest{}); err != nil {
			return c.fail(err)
		}
		return 0
	}
	if service.Serve == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon runtime is unavailable"})
	}
	if _, err := service.Serve(ctx, app.ServeDaemonRequest{}); err != nil {
		return c.fail(err)
	}
	return 0
}
