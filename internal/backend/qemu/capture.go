// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func (b *Backend) CaptureDisk(ctx context.Context, machine domain.Machine, parent, destination string) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	capturer, ok := b.tool().(interface {
		CaptureDisk(context.Context, toolqemu.Target, string, string, string) error
	})
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine backend does not support disk capture"}
	}
	return capturer.CaptureDisk(ctx, target, machine.DiskPath, parent, destination)
}
