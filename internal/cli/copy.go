// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/app"
	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type copyEndpoint struct {
	raw     string
	machine string
	path    string
	remote  bool
}

func (c *CLI) copyFiles(ctx context.Context, args []string, commandName string) int {
	usage := commandName + " <source> <destination>"
	if len(args) != 2 {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "copy source and destination are required",
			Fields: []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "usage", Value: usage}, {Label: "expected", Value: "exactly two path arguments"}},
		})
	}
	source := splitCopyEndpoint(args[0])
	destination := splitCopyEndpoint(args[1])
	if source.raw == "-" || destination.raw == "-" {
		endpoint := "destination"
		if source.raw == "-" {
			endpoint = "source"
		}
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "standard-stream copy is not supported",
			Fields: []diagnostic.Field{{Label: "command", Value: commandName}, {Label: "endpoint", Value: endpoint}, {Label: "received path", Value: "-"}},
			Hint:   "provide a local filesystem path instead of '-'",
		})
	}
	if source.remote && destination.remote {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "copying between machines is not supported",
			Fields: []diagnostic.Field{{Label: "source machine", Value: source.machine}, {Label: "destination machine", Value: destination.machine}},
			Hint:   "copy through a local filesystem path",
		})
	}
	if !source.remote && !destination.remote {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "copy requires one machine path",
			Fields: []diagnostic.Field{{Label: "usage", Value: usage}, {Label: "expected machine path", Value: "<machine>:<path>"}},
			Hint:   "prefix either the source or destination path with '<machine>:'",
		})
	}
	remote := source
	local := destination
	request := app.CopyMachineFilesRequest{Direction: toolscp.FromMachine}
	if destination.remote {
		remote, local = destination, source
		request.Direction = toolscp.ToMachine
	}
	if remote.machine == "" || remote.path == "" {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine copy path is incomplete",
			Fields: []diagnostic.Field{{Label: "received path", Value: remote.raw}, {Label: "expected machine path", Value: "<machine>:<path>"}},
		})
	}
	workingDirectory, err := c.currentWorkingDirectory()
	if err != nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "copy working directory cannot be determined", Cause: err})
	}
	localPath, err := absoluteCopyPath(workingDirectory, local.path)
	if err != nil {
		return c.fail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "local copy path is invalid",
			Fields: []diagnostic.Field{{Label: "received path", Value: local.path}}, Cause: err,
		})
	}
	request.Target, request.GuestPath, request.LocalPath = remote.machine, remote.path, localPath
	service := c.machineApplicationService()
	if service.CopyFiles == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine file-copy capability is unavailable"})
	}
	if err := service.CopyFiles(ctx, request); err != nil {
		var exit *toolscp.ExitError
		if errors.As(err, &exit) {
			code := exit.ExitCode()
			if code > 0 {
				return code
			}
		}
		return c.fail(err)
	}
	return 0
}

// splitCopyEndpoint follows Docker's colon disambiguation: absolute paths and
// relative paths whose prefix begins with '.' are local; otherwise the first
// colon separates a machine name from its guest path.
func splitCopyEndpoint(raw string) copyEndpoint {
	if filepath.IsAbs(raw) {
		return copyEndpoint{raw: raw, path: raw}
	}
	machine, path, found := strings.Cut(raw, ":")
	if !found || strings.HasPrefix(machine, ".") {
		return copyEndpoint{raw: raw, path: raw}
	}
	return copyEndpoint{raw: raw, machine: machine, path: path, remote: true}
}

func absoluteCopyPath(workingDirectory, path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	absolute, err := filepath.Abs(filepath.Join(workingDirectory, path))
	if err != nil {
		return "", err
	}
	separator := string(filepath.Separator)
	switch {
	case strings.HasSuffix(path, separator+"."):
		return absolute + separator + ".", nil
	case strings.HasSuffix(path, separator):
		return absolute + separator, nil
	default:
		return absolute, nil
	}
}
