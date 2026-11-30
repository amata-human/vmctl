// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func rejectOwnedDeviceMedia(ctx context.Context, r sqlRunner, machine, device string) error {
	volumes, err := listVolumes(ctx, r)
	if err != nil {
		return err
	}
	for _, v := range volumes {
		if v.OwnerDevice != nil && (machine != "" && v.OwnerTargetID == machine || device != "" && v.OwnerDevice.DeviceID == device) {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device media must be removed before its owner", Fields: []diagnostic.Field{{Label: "volume", Value: v.ID}, {Label: "target machine", Value: v.OwnerTargetID}, {Label: "device", Value: v.OwnerDevice.DeviceID}}, Hint: "finish target machine cleanup before removing its saved state"}
		}
	}
	return nil
}
