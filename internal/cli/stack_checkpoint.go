// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/stackbundle"
)

func (c *CLI) stackCheckpoint(ctx context.Context, command string, args []string, options stackOptions) int {
	if options.legacyQEMU {
		ctx = stackbundle.WithLegacyRuntimeOverride(ctx)
	}
	if command == "snapshot" && options.bundleInput != "" {
		if len(args) != 0 || options.fileSet || options.bundleOutput == "" || options.insecure || c.snapshotPasswordSet {
			return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "overlay conversion arguments are invalid", Hint: "use vm stack snapshot --bundle <plaintext-directory> --output <new-directory> without password options"})
		}
		cwd, err := c.currentWorkingDirectory()
		if err != nil {
			return c.fail(err)
		}
		input, output := options.bundleInput, options.bundleOutput
		if !filepath.IsAbs(input) {
			input = filepath.Join(cwd, input)
		}
		if !filepath.IsAbs(output) {
			output = filepath.Join(cwd, output)
		}
		service := c.stackApplicationService()
		if service.Relayer == nil {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "checkpoint overlay conversion is unavailable"})
		}
		if err := service.Relayer(ctx, input, output); err != nil {
			return c.fail(err)
		}
		c.printStdoutf("%s\n", output)
		return 0
	}
	if command == "snapshot" {
		command = "freeze"
	}
	if len(args) != 1 || options.fileSet || command == "freeze" && options.bundleOutput == "" {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack checkpoint arguments are invalid", Hint: "use 'vm stack freeze <stack> --output <directory>' or 'vm stack restore <directory>'"})
	}
	service := c.stackApplicationService()
	path := options.bundleOutput
	if command == "restore" {
		path = args[0]
	}
	if !filepath.IsAbs(path) {
		dir, err := c.currentWorkingDirectory()
		if err != nil {
			return c.fail(err)
		}
		path = filepath.Join(dir, path)
	}
	var err error
	protected := command == "freeze" && !options.insecure
	if command == "restore" {
		encrypted, checkErr := stackbundle.IsProtected(path)
		if checkErr != nil && !errors.Is(checkErr, os.ErrNotExist) {
			return c.fail(checkErr)
		}
		protected = encrypted
	}
	if protected {
		password, passwordErr := c.snapshotPassword(command == "freeze")
		if passwordErr != nil {
			return c.fail(passwordErr)
		}
		if command == "freeze" && service.FreezeProtected != nil {
			err = service.FreezeProtected(ctx, args[0], path, password)
		} else if command == "restore" && service.RestoreProtected != nil {
			err = service.RestoreProtected(ctx, path, password)
		} else {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "protected stack checkpoint capability is unavailable"})
		}
		if err != nil {
			return c.fail(err)
		}
		c.printStdoutf("%s\n", path)
		return 0
	}
	if command == "freeze" && service.Freeze != nil {
		err = service.Freeze(ctx, args[0], path)
	} else if command == "restore" && service.Restore != nil {
		err = service.Restore(ctx, path)
	} else {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack checkpoint capability is unavailable"})
	}
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s\n", path)
	return 0
}
