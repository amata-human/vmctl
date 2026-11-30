// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/logging"
)

func deviceStartCheck(devices *device.Service, version device.QEMUVersionReader, emit EmitEvent) func(context.Context, domain.Machine) error {
	return func(ctx context.Context, machine domain.Machine) error {
		warnings, err := devices.QEMUVersionWarnings(ctx, machine, version)
		if err != nil {
			return err
		}
		for _, warning := range warnings {
			if emit != nil {
				if err := emit(ctx, Event{Kind: EventDeviceQEMUVersionMismatch, Err: warning}); err != nil {
					return err
				}
			} else {
				// Recovery has no attached CLI; retain the warning in daemon logs.
				logging.Warn(ctx, warning.Error())
			}
		}
		return nil
	}
}
