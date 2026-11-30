// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
)

func (c *CLI) stackBundleTransfer(ctx context.Context, command string, args []string, options stackOptions) int {
	if len(args) != 1 || options.fileSet || command == "pull" && options.replace {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack bundle transfer arguments are invalid", Hint: "use 'vm stack push --bundle <directory> <reference> [--replace]' or 'vm stack pull --output <new-directory> <reference>'"})
	}
	ref, err := ociregistry.ParseReference(args[0], command == "push")
	if err != nil {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack bundle reference is invalid", Cause: err})
	}
	path := options.bundleInput
	if command == "pull" {
		path = options.bundleOutput
	}
	if !filepath.IsAbs(path) {
		cwd, err := c.currentWorkingDirectory()
		if err != nil {
			return c.fail(err)
		}
		path = filepath.Join(cwd, path)
	}
	service := c.stackApplicationService()
	var hash string
	if command == "push" && service.PushBundle != nil {
		hash, err = service.PushBundle(ctx, ref, path, options.replace)
	} else if command == "pull" && service.PullBundle != nil {
		hash, err = service.PullBundle(ctx, ref, path)
	} else {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack bundle registry capability is unavailable"})
	}
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s@%s\n", ref.Context().Name(), hash)
	return 0
}
