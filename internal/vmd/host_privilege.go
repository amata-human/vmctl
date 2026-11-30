// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

// RequireRestrictedHost verifies the BF4 policy already enforced by the device.
// The caller cannot select another machine, device, or a more privileged mode.
func (b *MediaBroker) RequireRestrictedHost(ctx context.Context, cid uint32) error {
	if b == nil || b.Power == nil {
		return hostPrivilegeFailure("broker is unavailable")
	}
	resolved, _, err := b.Power.resolve(ctx, cid)
	if err != nil {
		return err
	}
	release, err := b.Power.acquireTarget(ctx, resolved.Binding.TargetMachineID)
	if err != nil {
		return err
	}
	defer release()
	_, err = withBoundTarget(ctx, b.Power.OpenStore, resolved, func(store *state.Store, target domain.Machine) (struct{}, error) {
		devices, err := store.ListDevices(ctx)
		if err != nil {
			return struct{}{}, err
		}
		board, err := boundFirmwareBoard(devices, target.ID)
		if err != nil {
			return struct{}{}, err
		}
		// Require explicit configuration: do not infer a device package's defaults.
		if board.Parameters["privilege_mode"] != "zero-trust" {
			return struct{}{}, hostPrivilegeFailure("requires explicit privilege_mode=zero-trust on the bound BF4 board")
		}
		return struct{}{}, nil
	})
	return err
}

func hostPrivilegeFailure(reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC host privilege " + reason}
}
