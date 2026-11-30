// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import "github.com/NVIDIA/vmctl/internal/diagnostic"

// RequireRuntimeSupport keeps the format 1.0 frontend usable without allowing
// partially implemented execution paths to mutate host resources or legacy stacks.
func (c Config) RequireRuntimeSupport(operation string) error {
	if c.Version != FormatVersionV1 {
		return nil
	}
	return &diagnostic.Error{
		Code:    diagnostic.CodeUnavailable,
		Summary: "stack format 1.0 runtime operations are not implemented",
		Fields: []diagnostic.Field{
			{Label: "stack", Value: c.Name},
			{Label: "source", Value: c.Source},
			{Label: "command", Value: "vm stack " + operation},
		},
		Hint: "use 'vm stack validate' or 'vm stack config' to check this stack",
	}
}
