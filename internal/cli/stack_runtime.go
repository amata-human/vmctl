// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	urfavecli "github.com/urfave/cli/v3"
	"gopkg.in/yaml.v3"
)

// Reject the new frontend-only format before passToDaemon can contact a daemon
// or initialize local state. Legacy manifests retain their normal dispatch and
// validation path; this preflight never resolves their builds or environment.
func (c *CLI) stackRuntimeActions(command *urfavecli.Command) *urfavecli.Command {
	action := c.passToDaemon(command.Action)
	command.Action = func(ctx context.Context, command *urfavecli.Command) error {
		recordCommandName(ctx, command)
		manifestIndependent := command.Name == "down" && command.Args().Present() ||
			command.Name == "push" && command.String("bundle") != "" ||
			command.Name == "pull" && command.String("output") != ""
		if !manifestIndependent {
			if err := c.checkStackRuntimeFormat(command.String("file"), command.Name); err != nil {
				return &commandExit{code: 1, cause: err}
			}
		}
		return action(ctx, command)
	}
	return command
}

func (c *CLI) checkStackRuntimeFormat(path, operation string) error {
	if !filepath.IsAbs(path) {
		directory, err := c.currentWorkingDirectory()
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack working directory cannot be determined", Cause: err}
		}
		path = filepath.Join(directory, path)
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// A missing manifest has no format to preflight. The existing daemon
		// command owns its missing-file diagnostic, preserving legacy dispatch.
		return nil
	}
	if err != nil {
		return stackPreflightError(path, "stack file cannot be inspected", err)
	}
	if !info.Mode().IsRegular() {
		return stackPreflightError(path, "stack manifest must be a regular file", nil)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- inspect the user-selected stack manifest before runtime initialization
	if err != nil {
		return stackPreflightError(path, "stack file cannot be read", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack file is invalid",
			Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "problem", Value: "cannot parse YAML"}},
			Cause:  err, CauseSensitive: true}
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	root := document.Content[0]
	for index := 0; index+1 < len(root.Content); index += 2 {
		if root.Content[index].Value != "version" || root.Content[index+1].Value != vmstack.FormatVersionV1 {
			continue
		}
		config, err := vmstack.Load(path)
		if err != nil {
			return err
		}
		return config.RequireRuntimeSupport(operation)
	}
	return nil
}

func stackPreflightError(path, summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary,
		Fields: []diagnostic.Field{{Label: "expected stack file", Value: path}}, Cause: cause}
}
