// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	urfavecli "github.com/urfave/cli/v3"
)

func (c *CLI) completion(_ context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "completion shell is required", Fields: []diagnostic.Field{{Label: "usage", Value: "vm completion <bash|zsh|fish>"}}})
	}
	var script string
	switch args[0] {
	case "bash":
		script = `__vm_complete() {
  local IFS=$'\n'
  COMPREPLY=($(vm __complete "${COMP_WORDS[@]:1}"))
}
complete -F __vm_complete vm
`
	case "zsh":
		script = `#compdef vm
__vm_complete() {
  local -a replies
  replies=("${(@f)$(vm __complete "${(@)words[2,CURRENT-1]}" "$PREFIX")}")
  compadd -- $replies
}
compdef __vm_complete vm
`
	case "fish":
		script = `function __vm_complete
  set -l prefix (commandline -ct)
  vm __complete (commandline -opc)[2..-1] "$prefix"
end
complete -c vm -f -a '(__vm_complete)'
`
	default:
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "completion shell is not supported", Fields: []diagnostic.Field{{Label: "received shell", Value: args[0]}, {Label: "supported shells", Value: "bash, zsh, fish"}}})
	}
	c.printStdoutRaw(script)
	return 0
}

func (c *CLI) complete(ctx context.Context, args []string) int {
	if len(args) == 0 {
		c.completeCommandNames(nil, "")
		return 0
	}

	prefix := args[len(args)-1]
	parent := args[:len(args)-1]
	if c.completeCommandNames(parent, prefix) {
		if len(parent) == 1 && parent[0] == "publish" {
			return c.completeNetworkNames(ctx, c.completionApplicationService(), prefix)
		}
		return 0
	}
	// Route aliases through the same argument completion as their canonical path.
	args = append([]string(nil), args...)
	command := c.harness()
	for index := 0; index < len(args)-1; index++ {
		child := command.Command(args[index])
		if child == nil {
			break
		}
		args[index] = child.Name
		command = child
	}
	if args[0] == "machine" && len(args) >= 3 {
		args = args[1:]
	}
	if args[0] == "stack" {
		handled, err := c.completeStackImageArguments(args)
		if err != nil {
			return c.fail(err)
		}
		if handled {
			return 0
		}
	}
	if args[0] == "shell" {
		if len(args) == 3 && strings.HasPrefix("--", prefix) {
			c.printStdout("--")
			return 0
		}
		if len(args) > 2 {
			return 0
		}
	}
	service := c.completionApplicationService()
	if args[len(args)-2] == "--network" {
		return c.completeNetworkNames(ctx, service, prefix)
	}
	if args[len(args)-2] == "--ip" {
		response, err := service.Networks(ctx, app.CompletionRequest{})
		if err != nil {
			return c.fail(err)
		}
		for _, network := range response.Networks {
			candidate := network.Name + ":"
			if strings.HasPrefix(candidate, prefix) {
				c.printStdout(candidate)
			}
		}
		return 0
	}
	switch args[0] {
	case "start", "stop", "restart", "kill", "pause", "unpause", "rm", "clone", "shell", "health", "inspect", "logs", "console", "detach-config-drive":
		response, err := service.Machines(ctx, app.CompletionRequest{})
		if err != nil {
			return c.fail(err)
		}
		for _, machine := range response.Machines {
			idMatches := strings.HasPrefix(strings.ToLower(machine.ID), strings.ToLower(prefix))
			if strings.HasPrefix(machine.Name, prefix) || (args[0] == "console" && idMatches) {
				c.printStdout(machine.Name)
			}
			if args[0] != "console" && idMatches && machine.Name != machine.ID {
				c.printStdout(machine.ID)
			}
		}
	case "publish":
		if len(args) == 3 && (args[1] == "list" || args[1] == "ls") {
			response, err := service.Machines(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, machine := range response.Machines {
				if strings.HasPrefix(machine.Name, prefix) {
					c.printStdout(machine.Name)
				}
			}
		}
	case "unpublish":
		response, err := service.Machines(ctx, app.CompletionRequest{})
		if err != nil {
			return c.fail(err)
		}
		for _, machine := range response.Machines {
			for _, publication := range machine.Publications {
				candidate := fmt.Sprintf("%d/%s", publication.HostPort, publication.Protocol)
				if publication.ListenAddress != "127.0.0.1" {
					candidate = publication.Endpoint().HostPort() + "/" + publication.Protocol
				}
				if strings.HasPrefix(candidate, prefix) {
					c.printStdout(candidate)
				}
			}
		}
		return c.completeNetworkNames(ctx, service, prefix)
	case "run":
		response, err := service.Images(ctx, app.CompletionRequest{})
		if err != nil {
			return c.fail(err)
		}
		for _, image := range response.Images {
			if image.Current && strings.HasPrefix(image.Tag, prefix) {
				c.printStdout(image.Tag)
			}
		}
	case "image":
		if args[1] == "inspect" && slices.Contains(args[2:], "--remote") {
			return 0
		}
		if args[1] == "rm" || args[1] == "export" || args[1] == "push" || args[1] == "tag" || args[1] == "inspect" {
			response, err := service.Images(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, image := range response.Images {
				if strings.HasPrefix(strings.ToLower(image.Hash), strings.ToLower(prefix)) {
					c.printStdout(image.Hash)
				}
				if strings.HasPrefix(image.Tag, prefix) {
					c.printStdout(image.Tag)
				}
			}
		}
	case "rmi", "push", "tag":
		response, err := service.Images(ctx, app.CompletionRequest{})
		if err != nil {
			return c.fail(err)
		}
		for _, image := range response.Images {
			if strings.HasPrefix(strings.ToLower(image.Hash), strings.ToLower(prefix)) {
				c.printStdout(image.Hash)
			}
			if strings.HasPrefix(image.Tag, prefix) {
				c.printStdout(image.Tag)
			}
		}
	case "stack":
		if len(args) == 3 && (args[1] == "inspect" || args[1] == "down" || args[1] == "rm" || args[1] == "freeze" || args[1] == "snapshot") {
			stackService := c.stackApplicationService()
			if stackService.ListDeployments == nil {
				return c.fail(unavailableCompletion("stacks"))
			}
			response, err := stackService.ListDeployments(ctx, app.StackCatalogRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, deployment := range response.Stacks {
				if strings.HasPrefix(deployment.Registration.Name, prefix) {
					c.printStdout(deployment.Registration.Name)
				}
			}
		}
	case "network":
		if len(args) == 4 && args[1] == "link" && (args[2] == "create" || args[2] == "inspect" || args[2] == "reconcile" || args[2] == "remove") {
			response, err := service.Networks(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, network := range response.Networks {
				if strings.HasPrefix(network.Name, prefix) || strings.HasPrefix(strings.ToLower(network.ID), strings.ToLower(prefix)) {
					c.printStdout(network.Name)
				}
			}
			return 0
		}
		if len(args) == 4 && args[1] == "pair" && (args[2] == "offer" || args[2] == "accept" || args[2] == "complete") {
			response, err := service.Networks(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, network := range response.Networks {
				if strings.HasPrefix(network.Name, prefix) || strings.HasPrefix(strings.ToLower(network.ID), strings.ToLower(prefix)) {
					c.printStdout(network.Name)
				}
			}
			return 0
		}
		if len(args) == 3 && (args[1] == "destroy" || args[1] == "export" || args[1] == "unexport" || args[1] == "inspect") {
			response, err := service.Networks(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, network := range response.Networks {
				if strings.HasPrefix(network.Name, prefix) || strings.HasPrefix(strings.ToLower(network.ID), strings.ToLower(prefix)) {
					c.printStdout(network.Name)
				}
			}
		}
		if len(args) == 3 && (args[1] == "attach" || args[1] == "detach") {
			response, err := service.Networks(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, network := range response.Networks {
				if strings.HasPrefix(network.Name, prefix) || strings.HasPrefix(strings.ToLower(network.ID), strings.ToLower(prefix)) {
					c.printStdout(network.Name)
				}
			}
			return 0
		}
		if len(args) == 4 && (args[1] == "attach" || args[1] == "detach") {
			response, err := service.Machines(ctx, app.CompletionRequest{})
			if err != nil {
				return c.fail(err)
			}
			for _, machine := range response.Machines {
				if strings.HasPrefix(machine.Name, prefix) || strings.HasPrefix(strings.ToLower(machine.ID), strings.ToLower(prefix)) {
					c.printStdout(machine.Name)
				}
			}
		}
	}
	return 0
}

func (c *CLI) completeNetworkNames(ctx context.Context, service app.CompletionService, prefix string) int {
	response, err := service.Networks(ctx, app.CompletionRequest{})
	if err != nil {
		return c.fail(err)
	}
	for _, network := range response.Networks {
		if strings.HasPrefix(network.Name, prefix) {
			c.printStdout(network.Name)
		}
	}
	return 0
}

func (c *CLI) completionApplicationService() app.CompletionService {
	service := c.application.Completion
	if service.Machines == nil {
		service.Machines = func(context.Context, app.CompletionRequest) (app.MachineCompletions, error) {
			return app.MachineCompletions{}, unavailableCompletion("machines")
		}
	}
	if service.Images == nil {
		service.Images = func(context.Context, app.CompletionRequest) (app.ImageCompletions, error) {
			return app.ImageCompletions{}, unavailableCompletion("images")
		}
	}
	if service.Networks == nil {
		service.Networks = func(context.Context, app.CompletionRequest) (app.NetworkCompletions, error) {
			return app.NetworkCompletions{}, unavailableCompletion("networks")
		}
	}
	return service
}

func unavailableCompletion(resource string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "completion capability is unavailable", Fields: []diagnostic.Field{{Label: "resource", Value: resource}}}
}

// completeStackImageArguments reads only the manifest for VM-key completion.
// It never resolves images or invokes the publishing/deployment services.
func (c *CLI) completeStackImageArguments(args []string) (bool, error) {
	if len(args) < 3 {
		return false, nil
	}
	file, command, valueOption := "vm.yaml", "", ""
	selected := make(map[string]bool)
	positionalOnly := false
	for _, argument := range args[1 : len(args)-1] {
		if valueOption != "" {
			if valueOption == "f" {
				file = argument
			}
			valueOption = ""
			continue
		}
		if !positionalOnly {
			switch {
			case argument == "--":
				positionalOnly = true
				continue
			case argument == "-f" || argument == "--f" || argument == "--file":
				valueOption = "f"
				continue
			case argument == "--pull":
				valueOption = "pull"
				continue
			case strings.HasPrefix(argument, "-f=") || strings.HasPrefix(argument, "--f=") || strings.HasPrefix(argument, "--file="):
				_, file, _ = strings.Cut(argument, "=")
				continue
			case argument == "--replace" || strings.HasPrefix(argument, "--replace=") || argument == "--build" || argument == "--no-cache" || argument == "--force" || strings.HasPrefix(argument, "--pull="):
				continue
			case strings.HasPrefix(argument, "-"):
				return true, nil
			}
		}
		if command == "" {
			command = argument
		} else {
			selected[argument] = true
		}
	}
	prefix := args[len(args)-1]
	if command == "up" {
		policyPrefix, optionPrefix := prefix, ""
		if strings.HasPrefix(prefix, "--pull=") {
			policyPrefix = strings.TrimPrefix(prefix, "--pull=")
			optionPrefix = "--pull="
		} else if valueOption != "pull" {
			return false, nil
		}
		for _, policy := range []string{"missing", "never"} {
			if strings.HasPrefix(policy, policyPrefix) {
				c.printStdout(optionPrefix + policy)
			}
		}
		return true, nil
	}
	if command != "push" && command != "pull" {
		return false, nil
	}
	if valueOption != "" || !positionalOnly && strings.HasPrefix(prefix, "-") {
		return true, nil
	}
	if !filepath.IsAbs(file) {
		directory, err := c.currentWorkingDirectory()
		if err != nil {
			return true, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack working directory cannot be determined", Cause: err}
		}
		file = filepath.Join(directory, file)
	}
	config, err := vmstack.Load(file)
	if err != nil {
		return true, err
	}
	for _, name := range vmstack.SortedKeys(config.VMs) {
		if !selected[name] && strings.HasPrefix(name, prefix) {
			c.printStdout(name)
		}
	}
	return true, nil
}

func (c *CLI) completeCommandNames(path []string, prefix string) bool {
	command := commandAtPath(c.harness(), path)
	if command == nil {
		return false
	}
	var names []string
	for _, child := range command.Commands {
		if !child.Hidden {
			names = append(names, child.Names()...)
		}
	}
	if len(names) == 0 {
		return false
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			c.printStdout(name)
		}
	}
	return true
}

func commandAtPath(root *urfavecli.Command, path []string) *urfavecli.Command {
	current := root
	for _, name := range path {
		var next *urfavecli.Command
		for _, child := range current.Commands {
			if child.HasName(name) {
				next = child
				break
			}
		}
		if next == nil {
			return nil
		}
		current = next
	}
	return current
}
