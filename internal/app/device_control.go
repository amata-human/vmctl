// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func (e powerExecutor) ControlDevice(ctx context.Context, directory, target, action string, authorize func(context.Context) error, config vmdconfig.VMDConfig) (state device.ChipState, console io.ReadWriteCloser, returnErr error) {
	_, returnErr = e.withApplication(ctx, directory, config, "device lifecycle", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		if runtime.useDeviceMachine == nil {
			return domain.Machine{}, unavailableMachineOperation("control chip lifecycle")
		}
		return runtime.useDeviceMachine(ctx, target, authorize, action, func(ctx context.Context, machine domain.Machine) error {
			state.Power = "transitioning"
			if machine.Runtime != nil {
				state.Generation = machine.Runtime.Generation
			}
			switch machine.State {
			case domain.MachineStopped:
				if machine.Runtime == nil && machine.BootIntent == nil {
					state.Power = "off"
				}
			case domain.MachineRunning:
				state.Power = "on"
			case domain.MachineFrozen:
				state.Power = "paused"
			}
			if action == "console" {
				if state.Power != "on" && state.Power != "paused" {
					return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device chip console is unavailable", Fields: []diagnostic.Field{{Label: "power state", Value: state.Power}}}
				}
				if runtime.deviceConsole == nil {
					return unavailableMachineOperation("connect chip console")
				}
				var err error
				console, err = runtime.deviceConsole(ctx, machine)
				return err
			}
			return nil
		})
	})
	if returnErr != nil && console != nil {
		returnErr = errors.Join(returnErr, console.Close())
		console = nil
	}
	return
}

func (e powerExecutor) BootDeviceMedia(ctx context.Context, directory, target string, authorize func(context.Context) error, owner domain.Volume, source io.Reader, config vmdconfig.VMDConfig) error {
	_, err := e.withApplication(ctx, directory, config, "device boot", func(ctx context.Context, runtime Runtime) (domain.Machine, error) {
		if runtime.bootDeviceMedia == nil {
			return domain.Machine{}, unavailableMachineOperation("boot chip media")
		}
		return runtime.bootDeviceMedia(ctx, target, authorize, owner, source)
	})
	return err
}
