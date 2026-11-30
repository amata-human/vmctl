// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func (c *CLI) buildImage(ctx context.Context, args []string, tag, parent string, rawArguments []string, noCache bool, commandName string) int {
	if tag == "" || len(args) != 1 {
		summary := "image tag is required"
		usage := commandName + " -t <tag> [--from <image>] [--arg <name=value>...] [--no-cache] <directory>"
		fields := []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "expected option", Value: "-t <tag>"}, {Label: "usage", Value: usage}}
		if tag != "" {
			summary, fields = "build directory is required", []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "usage", Value: usage}}
		}
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: fields})
	}
	arguments, err := parseImageBuildArguments(rawArguments)
	if err != nil {
		return c.usageFail(err)
	}
	return c.buildImageWithArguments(ctx, tag, args[0], parent, arguments, noCache)
}

func (c *CLI) buildImageWithArguments(ctx context.Context, tag, directory, parent string, arguments map[string]string, noCache bool) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	service := c.imageApplicationService()
	if service.Build == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image build capability is unavailable"})
	}
	response, err := service.Build(ctx, app.BuildImageRequest{Tag: tag, Directory: directory, Parent: parent, Arguments: arguments, NoCache: noCache})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Image.Hash)
	return 0
}

func (c *CLI) imageTag(ctx context.Context, args []string, commandName string) int {
	usage := commandName + " <source> <target>"
	if len(args) == 0 {
		return c.usageFail(requiredInput("source image", commandName, usage))
	}
	if len(args) == 1 {
		return c.usageFail(requiredInput("target image tag", commandName, usage))
	}
	if len(args) != 2 {
		return c.usageFail(unexpectedArguments(commandName, args[2:], usage))
	}
	service := c.imageApplicationService()
	if service.Tag == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image tag capability is unavailable"})
	}
	response, err := service.Tag(ctx, app.TagImageRequest{Source: args[0], Target: args[1]})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Image.Hash)
	return 0
}

func parseImageBuildArguments(raw []string) (map[string]string, error) {
	arguments := make(map[string]string, len(raw))
	for index, entry := range raw {
		name, value, found := strings.Cut(entry, "=")
		if !found || name == "" {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image build argument is invalid", Fields: []diagnostic.Field{{Label: "argument", Value: "entry " + strconv.Itoa(index+1)}}, Hint: "use '--arg NAME=VALUE'; an empty value is allowed"}
		}
		if _, exists := arguments[name]; exists {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "image build argument is repeated", Fields: []diagnostic.Field{{Label: "argument", Value: name}}, Hint: "pass each image build argument once"}
		}
		arguments[name] = value
	}
	return arguments, nil
}

func (c *CLI) imagesList(ctx context.Context, args []string, quiet bool, commandName, format string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments(commandName, args, commandName+" [-q]"))
	}
	if err := validateOutputFormat(commandName, format); err != nil {
		return c.usageFail(err)
	}
	if quiet && format == "json" {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "quiet and JSON output cannot be combined", Fields: []diagnostic.Field{{Label: "command", Value: commandName}}})
	}
	service := c.imageApplicationService()
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image list capability is unavailable"})
	}
	response, err := service.List(ctx, app.ListImagesRequest{})
	if err != nil {
		return c.fail(err)
	}
	images := response.Images
	if format == "json" {
		return c.writeJSON(nonNilList(images))
	}
	if quiet {
		for _, image := range images {
			c.printStdout(image.Hash)
		}
		return 0
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "HASH\tNAME\tVERSION\tSIZE\tCREATED\tCURRENT")
	for _, image := range images {
		current := ""
		if image.Current {
			current = "yes"
		}
		c.printTablef(w, "%s\t%s\t%d\t%s\t%s\t%s\n", shortHash(image.Hash), image.Tag,
			image.Version, formatImageSize(image), image.CreatedAt.UTC().Format(time.RFC3339), current)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) imageLayers(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("image", "vm image layers", "vm image layers <name|hash>"))
	}
	if len(args) != 1 {
		return c.usageFail(unexpectedArguments("vm image layers", args[1:], "vm image layers <name|hash>"))
	}
	service := c.imageApplicationService()
	if service.Layers == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image layers capability is unavailable"})
	}
	response, err := service.Layers(ctx, app.ImageTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	for _, layer := range response.Images {
		c.printStdout(layer.Hash)
	}
	return 0
}

func formatImageSize(image domain.Image) string {
	if !image.Managed {
		return "-"
	}
	return formatIECBytes(image.SizeBytes)
}

func formatIECBytes(size int64) string {
	const base = int64(1024)
	if size < base {
		return strconv.FormatInt(size, 10) + " B"
	}
	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	value := float64(size)
	for index, unit := range units {
		value /= float64(base)
		if value < float64(base) || index == len(units)-1 {
			formatted := strconv.FormatFloat(value, 'f', 1, 64)
			return strings.TrimSuffix(formatted, ".0") + " " + unit
		}
	}
	return ""
}

func (c *CLI) imagesDelete(ctx context.Context, args []string, force bool, commandName string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("image", commandName, commandName+" [--force] <name|hash> [name|hash...]"))
	}
	service := c.imageApplicationService()
	if service.Delete == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image delete capability is unavailable"})
	}
	response, operationErr := service.Delete(ctx, app.DeleteImagesRequest{Targets: args, Force: force})
	for _, image := range response.Images {
		c.printStdout(image.Hash)
	}
	if operationErr != nil {
		return c.fail(operationErr)
	}
	return 0
}

func (c *CLI) imagesPrune(ctx context.Context, args []string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm images prune", args, "vm images prune"))
	}
	service := c.imageApplicationService()
	if service.Prune == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image prune capability is unavailable"})
	}
	response, err := service.Prune(ctx, app.PruneImagesRequest{})
	if err != nil {
		return c.fail(err)
	}
	for _, image := range response.Images {
		c.printStdout(image.Hash)
	}
	return 0
}

func (c *CLI) imageApplicationService() app.ImageService {
	return c.application.Images
}

func (c *CLI) imageCapture(ctx context.Context, args []string, tag string) int {
	const command = "vm image capture"
	const usage = "vm image capture -t <tag> <machine>"
	if len(args) == 0 {
		return c.usageFail(requiredInput("machine", command, usage))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments(command, args[1:], usage))
	}
	if tag == "" {
		return c.usageFail(requiredInput("image tag", command, usage))
	}
	service := c.imageApplicationService()
	if service.Capture == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image capture capability is unavailable"})
	}
	response, err := service.Capture(ctx, app.CaptureImageRequest{Target: args[0], Tag: tag})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Image.Hash)
	return 0
}
