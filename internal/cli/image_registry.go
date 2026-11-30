// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"strings"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
)

func (c *CLI) imageLogin(ctx context.Context, args []string, username string, passwordStdin bool, commandName string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("registry host", commandName, commandName+" <registry> --username <user> --password-stdin"))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments(commandName, []string{args[1]}, commandName+" <registry> --username <user> --password-stdin"))
	}
	registryHost := args[0]
	if username == "" {
		return c.usageFail(requiredInput("registry username", commandName, commandName+" <registry> --username <user> --password-stdin"))
	}
	if strings.ContainsAny(username, "\x00\r\n") {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "registry username is invalid", Fields: []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "expected", Value: "one non-empty line"}}})
	}
	registry, err := ociregistry.ParseRegistry(registryHost)
	if err != nil {
		return c.usageFail(ociregistry.InvalidReferenceError(commandName, registryHost, err))
	}
	if !passwordStdin {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "registry secret source is required", Fields: []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "expected option", Value: "--password-stdin"}}, Hint: "pipe the registry token or password through standard input"})
	}
	service := c.imageApplicationService()
	if service.Login == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image registry login capability is unavailable"})
	}
	result, err := service.Login(ctx, app.LoginImageRegistryRequest{Registry: registry.Name(), Username: username, Secret: c.Stdin})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(result.Registry)
	return 0
}

func (c *CLI) imageLogout(ctx context.Context, args []string, commandName string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("registry host", commandName, commandName+" <registry>"))
	}
	registry, err := ociregistry.ParseRegistry(args[0])
	if err != nil {
		return c.usageFail(ociregistry.InvalidReferenceError(commandName, args[0], err))
	}
	service := c.imageApplicationService()
	if service.Logout == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image registry logout capability is unavailable"})
	}
	result, err := service.Logout(ctx, app.LogoutImageRegistryRequest{Registry: registry.Name()})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(result.Registry)
	return 0
}

func (c *CLI) imagePush(ctx context.Context, args []string, replace bool, commandName string) int {
	usage := commandName + " " + imagePushArgs + " [--replace]"
	if len(args) == 0 {
		return c.usageFail(requiredInput("source image", commandName, usage))
	}
	if len(args) > 2 {
		return c.usageFail(unexpectedArguments(commandName, args[2:], usage))
	}
	rawReference := args[len(args)-1]
	reference, err := ociregistry.ParseReferenceWithDefaultRegistry(rawReference, true, c.VMDConfig.DefaultImageRegistry)
	if err != nil {
		if len(args) == 1 {
			return c.usageFail(&diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "source image tag cannot be used as a push destination",
				Fields: []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "source image", Value: args[0]}, {Label: "problem", Value: err.Error()}},
				Hint:   "provide a destination as the second argument, such as registry.example.com/team/image:tag", Cause: err,
			})
		}
		return c.usageFail(ociregistry.InvalidReferenceError(commandName, rawReference, err))
	}
	service := c.imageApplicationService()
	if service.Push == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image push capability is unavailable"})
	}
	response, err := service.Push(ctx, app.PushImageRequest{Target: args[0], Reference: reference, RequireTargetTag: len(args) == 1, Replace: replace})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Metadata.ManifestDigest)
	return 0
}

func (c *CLI) imagePull(ctx context.Context, args []string, tag string, replace bool, commandName string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("remote image reference", commandName, commandName+" <[registry/]repository[:tag|@digest]> [--tag <name>] [--replace]"))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments(commandName, []string{args[1]}, commandName+" <[registry/]repository[:tag|@digest]> [--tag <name>] [--replace]"))
	}
	rawReference := args[0]
	reference, err := ociregistry.ParseReferenceWithDefaultRegistry(rawReference, false, c.VMDConfig.DefaultImageRegistry)
	if err != nil {
		return c.usageFail(ociregistry.InvalidReferenceError(commandName, rawReference, err))
	}
	service := c.imageApplicationService()
	if service.Pull == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image pull capability is unavailable"})
	}
	result, err := service.Pull(ctx, app.PullImageRequest{Reference: reference, Tag: tag, Replace: replace})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(result.Image.Hash)
	return 0
}

func (c *CLI) imageInspect(ctx context.Context, args []string, remote bool, format string) int {
	const commandName = "vm image inspect"
	const usage = commandName + " [--remote] <name|hash|reference>"
	if len(args) == 0 {
		return c.usageFail(requiredInput("image", commandName, usage))
	}
	if len(args) != 1 {
		return c.usageFail(unexpectedArguments(commandName, args[1:], usage))
	}
	if err := validateOutputFormat(commandName, format); err != nil {
		return c.usageFail(err)
	}
	service := c.imageApplicationService()
	if service.Inspect == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image inspection capability is unavailable"})
	}
	response, err := service.Inspect(ctx, app.InspectImageRequest{Target: args[0], Remote: remote})
	if err != nil {
		return c.fail(err)
	}
	if format == "text" {
		if image := response.Local; image != nil {
			c.printStdoutf("NAME\t%s\nHASH\t%s\nARCH\t%s\nSIZE\t%s\n", image.Tag, image.Hash, image.Arch, formatImageSize(*image))
		} else if manifest := response.Remote; manifest != nil {
			c.printStdoutf("REFERENCE\t%s\nHASH\t%s\nARCH\t%s\nMANIFEST\t%s\n", args[0], manifest.VMHash, manifest.Arch, manifest.ManifestDigest)
		}
		return 0
	}
	if response.Local != nil {
		return c.writeJSON(response.Local)
	}
	return c.writeJSON(response.Remote)
}
