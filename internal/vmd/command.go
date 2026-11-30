// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"io"

	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// CommandInvocation is one authenticated CLI request executed inside the
// daemon process. Directory and Environment are request-scoped values from the
// client; implementations must not apply them to process-global state.
type CommandInvocation struct {
	Arguments     []string
	Directory     string
	Environment   []string
	StateDir      string
	Configuration vmdconfig.VMDConfig
	Stdin         io.Reader
	Stdout        io.Writer
	Stderr        io.Writer
}

// CommandRunner executes one daemon-owned CLI request in the calling
// goroutine. Cancellation is cooperative through ctx.
type CommandRunner func(context.Context, CommandInvocation) (int, error)
