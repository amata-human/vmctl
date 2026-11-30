// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func (c *CLI) imageExport(ctx context.Context, args []string, output string, flatten bool) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("image", "vm image export", "vm image export <name|hash> [--flatten] --output <path|->"))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments("vm image export", []string{args[1]}, "vm image export <name|hash> [--flatten] --output <path|->"))
	}
	if output == "" {
		return c.usageFail(requiredInput("output path", "vm image export", "vm image export <name|hash> [--flatten] --output <path|->"))
	}
	service := c.imageApplicationService()
	if service.Export == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image export capability is unavailable"})
	}
	result, err := service.Export(ctx, app.ExportImageRequest{
		Target: args[0], Destination: output, Output: c.Stdout, Flatten: flatten,
	})
	if err != nil {
		return c.fail(err)
	}
	if !result.Streamed {
		c.printStdout(result.Image.Hash)
	}
	return 0
}

func (c *CLI) imageImport(ctx context.Context, args []string, tag string, replace bool) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("image artifact", "vm image import", "vm image import <path|-> [--tag <name>] [--replace]"))
	}
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments("vm image import", []string{args[1]}, "vm image import <path|-> [--tag <name>] [--replace]"))
	}
	service := c.imageApplicationService()
	if service.Import == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image import capability is unavailable"})
	}
	response, err := service.Import(ctx, app.ImportImageRequest{
		SourcePath: args[0], Input: c.Stdin, Tag: tag, Replace: replace,
	})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Image.Hash)
	return 0
}
