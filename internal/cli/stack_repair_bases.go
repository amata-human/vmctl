// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"path/filepath"
)

func (c *CLI) stackRepairCheckpoint(ctx context.Context, args []string, options stackOptions) int {
	if len(args) != 1 || options.bundleInput == "" || options.fileSet {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack checkpoint repair arguments are invalid", Hint: "use 'vm stack repair-checkpoint <stack> --bundle <original-checkpoint>'"})
	}
	path := options.bundleInput
	if !filepath.IsAbs(path) {
		cwd, err := c.currentWorkingDirectory()
		if err != nil {
			return c.fail(err)
		}
		path = filepath.Join(cwd, path)
	}
	repair := c.stackApplicationService().RepairCheckpoint
	if repair == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack checkpoint repair capability is unavailable"})
	}
	if err := repair(ctx, args[0], path); err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s: checkpoint metadata repaired\n", args[0])
	return 0
}
