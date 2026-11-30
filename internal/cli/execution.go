// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/machineview"
	"github.com/NVIDIA/vmctl/internal/projectconfig"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	urfavecli "github.com/urfave/cli/v3"
)

type executionMode uint8

const (
	// executionLocal runs Actions in the current process for root and tests.
	executionLocal executionMode = iota
	// executionClient forwards daemon-owned Actions from the user-facing CLI.
	executionClient
	// executionDaemon runs daemon-owned Actions in a request goroutine.
	executionDaemon
)

type actionApplication uint8

const (
	noApplication actionApplication = iota
	processApplication
	stateApplication
)

type actionPolicy struct {
	application actionApplication
	dispatch    bool
	allowDaemon bool
}

type daemonDispatch func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error)

func (c *CLI) localAction(action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return c.ownedAction(actionPolicy{}, action)
}

func (c *CLI) localProcessAction(action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return c.ownedAction(actionPolicy{application: processApplication}, action)
}

func (c *CLI) localStateAction(action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return c.ownedAction(actionPolicy{application: stateApplication}, action)
}

func (c *CLI) daemonLocalAction(action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return c.ownedAction(actionPolicy{allowDaemon: true}, action)
}

func (c *CLI) daemonLocalProcessAction(action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return c.ownedAction(actionPolicy{application: processApplication, allowDaemon: true}, action)
}

func (c *CLI) passToDaemon(action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return c.ownedAction(actionPolicy{application: stateApplication, dispatch: true, allowDaemon: true}, action)
}

func (c *CLI) ownedAction(policy actionPolicy, action urfavecli.ActionFunc) urfavecli.ActionFunc {
	return func(ctx context.Context, command *urfavecli.Command) error {
		recordCommandName(ctx, command)
		if c.executionMode == executionDaemon && !policy.allowDaemon {
			return &commandExit{code: 1, cause: &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "command cannot be executed by vm daemon",
				Fields: []diagnostic.Field{{Label: "command", Value: command.FullName()}},
				Hint:   "run administrative and diagnostic commands through the vm CLI",
			}}
		}
		if policy.dispatch && c.executionMode == executionClient {
			return c.dispatchAction(ctx, command)
		}
		if policy.dispatch && c.executionMode == executionLocal {
			if _, err := c.selectedStateDirectory(); err != nil {
				return &commandExit{code: 1, cause: err}
			}
		}
		actionCtx := ctx
		cancelAction := func() {}
		if policy.dispatch {
			config := c.VMDConfig
			if config == (vmdconfig.VMDConfig{}) {
				config = vmdconfig.Default()
			}
			actionCtx, cancelAction = context.WithTimeout(ctx, config.ActionTimeout)
		}
		defer cancelAction()
		if err := c.initializeActionApplication(actionCtx, policy.application); err != nil {
			return &commandExit{code: 1, cause: err}
		}
		return action(actionCtx, command)
	}
}

func (c *CLI) initializeActionApplication(ctx context.Context, application actionApplication) error {
	switch application {
	case noApplication:
		return nil
	case processApplication:
		return c.initializeProcessApplication(ctx)
	case stateApplication:
		directory, err := c.selectedStateDirectory()
		if err != nil {
			return err
		}
		if c.stateDirectorySelected != nil {
			if err := c.stateDirectorySelected(directory); err != nil {
				return err
			}
		}
		return c.initializeState(ctx, directory)
	default:
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "command application policy is invalid"}
	}
}

func (c *CLI) dispatchAction(ctx context.Context, command *urfavecli.Command) error {
	if c.daemonDispatch == nil {
		return &commandExit{code: 1, cause: &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon dispatch is unavailable"}}
	}
	directory, err := c.selectedStateDirectory()
	if err != nil {
		return &commandExit{code: 1, cause: err}
	}
	arguments := c.arguments
	if (command.FullName() == "vm ps" || command.FullName() == "vm machine list") && !command.IsSet("columns") && !command.Bool("quiet") && command.String("format") == "text" && len(c.psColumns) != 0 {
		arguments = append([]string(nil), c.arguments...)
		arguments = append(arguments, "--columns", strings.Join(machineview.Names(c.psColumns), ","))
	}
	code, err := c.daemonDispatch(ctx, arguments, directory, c.VMDConfig)
	if err != nil {
		if code == 0 {
			code = 1
		}
		return &commandExit{code: code, cause: err}
	}
	if code != 0 {
		return &commandExit{code: code}
	}
	return nil
}

func (c *CLI) selectedStateDirectory() (string, error) {
	if c.stateDirectoryResolved {
		return c.resolvedStateDirectory, nil
	}
	if c.executionMode == executionDaemon && c.daemonStateDirectory != "" {
		if c.requestedStateDirectory != "" {
			requested, err := absoluteStateDirectoryFrom(c.workingDirectory, c.requestedStateDirectory)
			if err != nil {
				return "", err
			}
			if requested != c.daemonStateDirectory {
				return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon state directory does not match the authenticated request", Fields: []diagnostic.Field{{Label: "requested state directory", Value: requested}, {Label: "authenticated state directory", Value: c.daemonStateDirectory}}}
			}
		}
		c.resolvedStateDirectory = c.daemonStateDirectory
		c.stateDirectoryResolved = true
		return c.resolvedStateDirectory, nil
	}
	directory := c.requestedStateDirectory
	if directory != "" {
		absolute, err := absoluteStateDirectory(directory)
		if err != nil {
			return "", err
		}
		directory = absolute
		if c.executionMode != executionDaemon {
			config, err := projectconfig.Discover(directory)
			if err != nil {
				return "", err
			}
			if config.Path != "" {
				c.VMDConfig = config.VMDConfig
				if config.Output != nil {
					c.psColumns = append([]machineview.Column(nil), config.Output.PSColumns...)
				}
			}
		}
		c.resolvedStateDirectory = absolute
		c.stateDirectoryResolved = true
		return c.resolvedStateDirectory, nil
	}
	config, err := projectconfig.Discover("")
	if err != nil {
		return "", err
	}
	if c.executionMode != executionDaemon && config.Path != "" {
		c.VMDConfig = config.VMDConfig
		if config.Output != nil {
			c.psColumns = append([]machineview.Column(nil), config.Output.PSColumns...)
		}
	}
	directory = config.StateDir
	if directory == "" {
		if os.Getenv("VM_STATE_DIR") == "" && c.defaultStateDirectory != nil {
			selected, ok, defaultErr := c.defaultStateDirectory()
			if defaultErr != nil {
				return "", defaultErr
			}
			if ok {
				directory = selected
			}
		}
	}
	if directory == "" {
		var err error
		directory, err = state.DefaultDir()
		if err != nil {
			return "", err
		}
	}
	absolute, err := absoluteStateDirectory(directory)
	if err != nil {
		return "", err
	}
	c.resolvedStateDirectory = absolute
	c.stateDirectoryResolved = true
	return c.resolvedStateDirectory, nil
}

func absoluteStateDirectory(directory string) (string, error) {
	return absoluteStateDirectoryFrom("", directory)
}

func absoluteStateDirectoryFrom(base, directory string) (string, error) {
	var absolute string
	var err error
	if filepath.IsAbs(directory) || base == "" {
		absolute, err = filepath.Abs(directory)
	} else {
		absolute, err = filepath.Abs(filepath.Join(base, directory))
	}
	if err != nil {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "state directory path is invalid",
			Fields: []diagnostic.Field{{Label: "received path", Value: directory}}, Cause: err,
		}
	}
	return filepath.Clean(absolute), nil
}

func (c *CLI) wrapCommandActions(command *urfavecli.Command, wrap func(urfavecli.ActionFunc) urfavecli.ActionFunc) *urfavecli.Command {
	if command.Action != nil {
		command.Action = wrap(command.Action)
	}
	for _, child := range command.Commands {
		c.wrapCommandActions(child, wrap)
	}
	return command
}

func (c *CLI) localActions(command *urfavecli.Command) *urfavecli.Command {
	return c.wrapCommandActions(command, c.localAction)
}

func (c *CLI) localProcessActions(command *urfavecli.Command) *urfavecli.Command {
	return c.wrapCommandActions(command, c.localProcessAction)
}

func (c *CLI) localStateActions(command *urfavecli.Command) *urfavecli.Command {
	return c.wrapCommandActions(command, c.localStateAction)
}

func (c *CLI) daemonActions(command *urfavecli.Command) *urfavecli.Command {
	return c.wrapCommandActions(command, c.passToDaemon)
}

func (c *CLI) daemonLocalActions(command *urfavecli.Command) *urfavecli.Command {
	return c.wrapCommandActions(command, c.daemonLocalAction)
}

func (c *CLI) daemonLocalProcessActions(command *urfavecli.Command) *urfavecli.Command {
	return c.wrapCommandActions(command, c.daemonLocalProcessAction)
}
