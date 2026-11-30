// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func (c *CLI) networkAttach(ctx context.Context, args []string, ip, mac string) int {
	if len(args) != 2 {
		return c.usageFail(requiredInput("network and machine", "vm network attach", "vm network attach [--ip <CIDR>] [--mac <MAC>] <network> <machine>"))
	}
	service := c.machineApplicationService()
	if service.AttachNetwork == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine network attach capability is unavailable"})
	}
	response, err := service.AttachNetwork(ctx, app.AttachMachineNetworkRequest{Network: args[0], Target: args[1], IP: ip, MAC: mac})
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s\n", response.Machine.ID)
	return 0
}

func (c *CLI) networkDetach(ctx context.Context, args []string) int {
	if len(args) != 2 {
		return c.usageFail(requiredInput("network and machine", "vm network detach", "vm network detach [--force] <network> <machine>"))
	}
	service := c.machineApplicationService()
	if service.DetachNetwork == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine network detach capability is unavailable"})
	}
	response, err := service.DetachNetwork(ctx, app.DetachMachineNetworkRequest{Network: args[0], Target: args[1]})
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("%s\n", response.Machine.ID)
	return 0
}
