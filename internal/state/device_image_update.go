// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"sort"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// ValidateDeviceImageUpdates checks the snapshot without requiring stopped
// guests. UpdateDeviceImages repeats this check inside its write transaction.
func (s *Store) ValidateDeviceImageUpdates(ctx context.Context, stack string, updates []domain.DeviceImageUpdate) error {
	devices, err := s.ListDevices(ctx)
	if err != nil {
		return err
	}
	return validateDeviceImageUpdates(stack, devices, updates)
}

func validateDeviceImageUpdates(stack string, devices []domain.VirtualDevice, updates []domain.DeviceImageUpdate) error {
	byID := make(map[string]domain.VirtualDevice, len(devices))
	for _, d := range devices {
		byID[d.ID] = d
	}
	seen := make(map[string]bool)
	for _, update := range updates {
		expected, desired := update.Expected, update.Desired
		current, ok := byID[expected.ID]
		if !ok || seen[expected.ID] || !reflect.DeepEqual(current, expected) {
			return deviceImageUpdateConflict(expected.Name, "saved device or bindings changed")
		}
		seen[expected.ID] = true
		if expected.Stack != stack || expected.Phase != "ready" || !singleOrigin(expected) || !singleOrigin(desired) || !deviceartifact.ValidDigest(desired.ImageDigest) || desired.Library == "" {
			return deviceImageUpdateConflict(expected.Name, "device is not eligible for an image update")
		}
		// Only the package selection and shared device parameters can change.
		desired.Parameters = expected.Parameters
		desired.Image, desired.Build, desired.ImageDigest, desired.Library = expected.Image, expected.Build, expected.ImageDigest, expected.Library
		if !reflect.DeepEqual(desired, expected) {
			return deviceImageUpdateConflict(expected.Name, "device identity, descriptor, or bindings changed")
		}
	}
	return nil
}

// UpdateDeviceImages switches the entire set atomically. Lifecycle claims fence
// starts that have read old metadata but have not yet published runtime state.
func (s *Store) UpdateDeviceImages(ctx context.Context, stack string, updates []domain.DeviceImageUpdate) (returnErr error) {
	machineIDs := make(map[string]bool)
	for _, update := range updates {
		for _, port := range update.Expected.Ports {
			if port.MachineID != "" {
				machineIDs[port.MachineID] = true
			}
		}
	}
	ids := make([]string, 0, len(machineIDs))
	for id := range machineIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		release, err := s.ClaimMachineOperation(ctx, id)
		if err != nil {
			return err
		}
		defer func() { returnErr = errors.Join(returnErr, release()) }()
	}
	return s.write(ctx, "update device images", func(r *sql.Conn) error {
		if err := rejectStackTeardown(ctx, r, stack); err != nil {
			return err
		}
		devices, err := listDevices(ctx, r)
		if err != nil {
			return err
		}
		if err := validateDeviceImageUpdates(stack, devices, updates); err != nil {
			return err
		}
		machines, err := listMachines(ctx, r)
		if err != nil {
			return err
		}
		for _, update := range updates {
			if update.Expected.ImageDigest == update.Desired.ImageDigest && update.Expected.Library == update.Desired.Library && maps.Equal(update.Expected.Parameters, update.Desired.Parameters) {
				continue
			}
			for _, machine := range machines {
				for _, a := range machine.Devices {
					if a.DeviceID == update.Expected.ID && (machine.State != domain.MachineStopped || machine.Runtime != nil || machine.BootIntent != nil) {
						return deviceImageUpdateConflict(update.Expected.Name, "an attached machine is not fully stopped")
					}
				}
			}
		}
		for _, update := range updates {
			d := update.Desired
			parameters, err := json.Marshal(d.Parameters)
			if err != nil {
				return err
			}
			if _, err := r.ExecContext(ctx, `UPDATE virtual_devices SET image=?, build=?, image_digest=?, library=?, parameters=? WHERE id=?`, d.Image, d.Build, d.ImageDigest, d.Library, string(parameters), d.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// singleOrigin reports whether a device is selected by exactly one of a registry
// reference or a local build directory.
func singleOrigin(d domain.VirtualDevice) bool { return (d.Image == "") != (d.Build == "") }

func deviceImageUpdateConflict(name, reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device image update cannot be applied",
		Fields: []diagnostic.Field{{Label: "device", Value: name}, {Label: "reason", Value: reason}},
		Hint:   "inspect the stack and retry 'vm stack up'"}
}
