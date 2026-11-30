// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/app"
)

func (c *CLI) detachConfigDrive(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("machine", "vm machine detach-config-drive", "vm machine detach-config-drive <machine>"))
	}
	response, err := c.machineApplicationService().DetachConfigDrive(ctx, app.MachineTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Machine.ID)
	return 0
}
