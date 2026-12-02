// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func (b *Backend) SaveExecution(ctx context.Context, machine domain.Machine, path string, bandwidth uint64) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	client, ok := b.tool().(interface {
		SaveExecution(context.Context, toolqemu.Target, string, uint64) error
	})
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine backend does not support execution capture"}
	}
	return client.SaveExecution(ctx, target, path, bandwidth)
}

// FreezeDevices forms the native-worker barrier after all guest CPUs stop.
func (b *Backend) FreezeDevices(ctx context.Context, machine domain.Machine) error {
	return b.setDevicesFrozen(ctx, machine, true)
}

func (b *Backend) setDevicesFrozen(ctx context.Context, machine domain.Machine, frozen bool) error {
	index := 0
	for _, d := range machine.Devices {
		layout := d.Descriptor.Ports[d.Port]
		if layout.Chip {
			continue
		}
		if layout.UsesUSB(d.Parameters) || !layout.Checkpoint {
			if frozen {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device does not support checkpoints"}
			}
			index++
			continue
		}
		target, err := runtimeTarget(machine)
		if err != nil {
			return err
		}
		client, ok := b.tool().(interface {
			SetDeviceFrozen(context.Context, toolqemu.Target, int, bool) error
		})
		if !ok {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device checkpoint control is unavailable"}
		}
		if err := client.SetDeviceFrozen(ctx, target, index, frozen); err != nil {
			return err
		}
		index++
	}
	return nil
}
