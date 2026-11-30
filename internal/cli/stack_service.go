// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"github.com/NVIDIA/vmctl/internal/app"
)

func (c *CLI) stackApplicationService() app.StackService {
	return c.application.Stacks
}
