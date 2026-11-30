// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwarepackage"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func newMachineResources(store *state.Store, disk lifecycle.MachineDisk, runtime backend.VM, networks network.Manager, config vmdconfig.VMDConfig, devices *device.Service, version device.QEMUVersionReader, firmware *firmwarepackage.Service, media lifecycle.MediaCleaner, emit EmitEvent) lifecycle.MachineService {
	deps := lifecycle.MachineDependencies{Store: store, Disk: disk, Backend: runtime, Network: networks, Config: config, Media: media}
	deps.BeforeStart = func(ctx context.Context, machine domain.Machine) error {
		if err := firmware.CheckMachine(ctx, machine); err != nil {
			return err
		}
		if version != nil {
			return deviceStartCheck(devices, version, emit)(ctx, machine)
		}
		return nil
	}
	return lifecycle.NewMachineServiceWithDependencies(deps)
}
