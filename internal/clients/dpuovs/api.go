// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dpuovs isolates the fixed host tools used by the behavioral DPU
// NVUE-to-OVS adapter.
package dpuovs

import "context"

// Client runs one allowlisted OVS dataplane command without a shell.
type Client interface {
	Run(context.Context, string, ...string) (string, error)
}
