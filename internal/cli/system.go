// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	urfavecli "github.com/urfave/cli/v3"
)

func (c *CLI) systemCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name: "system", Usage: "clean up images and build diagnostics", OnUsageError: frameworkUsageError,
		Action: commandActionFor(func(_ context.Context, command *urfavecli.Command) int {
			if command.Args().Present() {
				return c.usageFail(unknownSubcommand("system", command.Args().First(), "prune"))
			}
			return c.usageFail(&diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "system command required",
				Fields: []diagnostic.Field{{Label: "usage", Value: "vm system prune [--all]"}},
				Hint:   "run 'vm system --help' to see available commands",
			})
		}),
		Commands: []*urfavecli.Command{
			commandLeaf("prune", "remove unused older image versions and saved image-build failures", "", func(ctx context.Context, command *urfavecli.Command) int {
				return c.systemPrune(ctx, command.Args().Slice(), command.Bool("all"))
			}, boolOption("all", "also remove unused current image versions and their tags", "a")),
		},
	}
}

func (c *CLI) systemPrune(ctx context.Context, args []string, all bool) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm system prune", args, "vm system prune [--all]"))
	}
	if c.application.System.Prune == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "system prune capability is unavailable"})
	}
	response, err := c.application.System.Prune(ctx, app.PruneSystemRequest{All: all})
	if err == nil || len(response.Images) != 0 || len(response.FailureBundles) != 0 {
		c.printStdout(fmt.Sprintf("Removed image versions: %d\nRemoved image-build failure bundles: %d", len(response.Images), len(response.FailureBundles)))
	}
	if err != nil {
		return c.fail(err)
	}
	return 0
}
