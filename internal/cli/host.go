// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/host"
)

func (c *CLI) host(_ context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("host command", "vm host", "vm host <deps|setup> [options]"))
	}
	return c.usageFail(unknownSubcommand("host", args[0], "deps or setup"))
}

func (c *CLI) hostApplicationService() app.HostService {
	return c.application.Host
}

func (c *CLI) hostDeps(ctx context.Context, args []string, install, buildTools, nativeDevices, acceptAll bool) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm host deps", args, "vm host deps [--install] [--build-tools] [--native-devices] [--accept-all]"))
	}
	service := c.hostApplicationService()
	if service.Dependencies == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host setup is unavailable"})
	}
	if _, err := service.Dependencies(ctx, app.HostDependenciesRequest{Install: install, BuildTools: buildTools, NativeDevices: nativeDevices, AcceptAll: acceptAll}); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) hostSetup(ctx context.Context, args []string, options host.SetupOptions) int {
	if len(args) != 0 || options.UserID < 0 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "host setup options are invalid", Fields: []diagnostic.Field{{Label: "command", Value: "vm host setup"}, {Label: "usage", Value: "vm host setup [--apply] [--development] [--skip-deps] [--build-tools] [--native-devices] [--device-builds] [--accept-all] [--user-id UID]"}}})
	}
	service := c.hostApplicationService()
	if service.Setup == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host setup is unavailable"})
	}
	if _, err := service.Setup(ctx, app.HostSetupRequest{
		Apply: options.Apply, Development: options.Development,
		SkipDeps: options.SkipDeps, BuildTools: options.BuildTools, UserID: options.UserID, NativeDevices: options.NativeDevices,
		DeviceBuilds: options.DeviceBuilds, AcceptAll: options.AcceptAll,
	}); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) doctor(ctx context.Context) int {
	service := c.hostApplicationService()
	if service.Inspect == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host readiness inspection is unavailable"})
	}
	report, inspectErr := service.Inspect(ctx, app.InspectHostRequest{})
	for _, check := range report.Checks {
		status := "ok"
		if !check.OK {
			status = "missing"
		}
		requirement := "optional"
		if check.Required {
			requirement = "required"
		}
		c.printStdoutf("%-10s %-8s %-8s %s\n", check.Name, status, requirement, check.Detail)
	}
	if inspectErr != nil {
		return c.fail(inspectErr)
	}
	return 0
}

func (c *CLI) qemuBuild(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("output directory", "vm host qemu-build", "vm host qemu-build OUTPUT_DIRECTORY"))
	}
	service := c.hostApplicationService()
	if service.BuildQEMU == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU build service is unavailable"})
	}
	path, err := service.BuildQEMU(ctx, args[0])
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s\n", path)
	return 0
}
func (c *CLI) qemuUse(ctx context.Context, args []string) int {
	if len(args) != 2 {
		return c.usageFail(requiredInput("runtime directory and build ID", "vm host qemu-use", "vm host qemu-use DIRECTORY BUILD_ID"))
	}
	service := c.hostApplicationService()
	if service.UseQEMU == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU runtime selection service is unavailable"})
	}
	path, err := service.UseQEMU(ctx, args[0], args[1])
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s\n", path)
	return 0
}
