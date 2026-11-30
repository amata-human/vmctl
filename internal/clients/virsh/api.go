// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package virsh isolates the argv-based virsh-compatible command boundary.
package virsh

import "context"

// Client invokes a virsh-compatible executable without a shell.
type Client interface {
	Run(context.Context, ...string) ([]byte, error)
}
