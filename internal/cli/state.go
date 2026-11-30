// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	urfavecli "github.com/urfave/cli/v3"
)

func (c *CLI) stateCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name: "state", Usage: "manage daemon-registered state directories", OnUsageError: frameworkUsageError,
		Action: commandActionFor(func(_ context.Context, command *urfavecli.Command) int {
			if command.Args().Present() {
				return c.usageFail(unknownSubcommand("state", command.Args().First(), "list, default, or rm"))
			}
			return c.usageFail(&diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "state command required",
				Fields: []diagnostic.Field{{Label: "usage", Value: "vm state <list|default|rm>"}},
				Hint:   "run 'vm state --help' to see available commands",
			})
		}),
		Commands: []*urfavecli.Command{
			outputCommand("list", "list daemon-registered state directories", "", "text", c.stateDirectories),
			leaf("default", "select the default state directory", "<id|path|name>", c.setDefaultStateDirectory),
			leaf("rm", "remove a stopped state directory and its registration", "<id>", c.removeStateDirectory),
		},
	}
}

func (c *CLI) removeStateDirectory(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("state ID", "vm state rm", "vm state rm <id>"))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments("vm state rm", args[1:], "vm state rm <id>"))
	}
	if c.stateRemove == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon state removal capability is unavailable"})
	}
	removed, err := c.stateRemove(ctx, args[0])
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(removed.Directory)
	return 0
}

func (c *CLI) stateDirectories(ctx context.Context, args []string, format string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm state list", args, "vm state list"))
	}
	if c.stateList == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon state registry capability is unavailable"})
	}
	states, err := c.stateList(ctx)
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		return c.writeJSON(nonNilList(states))
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "ID\tNAME\tDEFAULT\tPATH")
	for _, state := range states {
		selected := ""
		if state.Default {
			selected = "*"
		}
		c.printTablef(w, "%s\t%s\t%s\t%s\n", shortID(state.ID), state.Name, selected, state.Directory)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) setDefaultStateDirectory(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("state directory", "vm state default", "vm state default <id|path|name>"))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments("vm state default", args[1:], "vm state default <id|path|name>"))
	}
	if c.stateDefault == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon state registry capability is unavailable"})
	}
	target := args[0]
	if !filepath.IsAbs(target) && strings.ContainsRune(target, filepath.Separator) {
		absolute, err := absoluteStateDirectory(target)
		if err != nil {
			return c.fail(err)
		}
		target = absolute
	}
	selected, err := c.stateDefault(ctx, target)
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(selected.Directory)
	return 0
}
