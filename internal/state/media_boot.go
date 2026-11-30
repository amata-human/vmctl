// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"context"
	"database/sql"

	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func validateDeviceMediaOwner(ctx context.Context, r sqlRunner, volume domain.Volume) error {
	m := volume.OwnerDevice
	if err := bootselection.ValidateMediaSelection(volume.BootSelection()); err != nil {
		return err
	}
	devices, err := listDevices(ctx, r)
	if err != nil {
		return err
	}
	for _, d := range devices {
		if d.ID != m.DeviceID || d.LifecycleEpoch != m.Epoch || m.Epoch == "" || d.Phase != "ready" {
			continue
		}
		if err := rejectStackTeardown(ctx, r, d.Stack); err != nil {
			return err
		}
		for _, p := range d.Ports {
			if p.Name == m.Port && p.BindingID == m.BindingID && p.MachineID == volume.OwnerTargetID && d.AllowsOperation(p, "boot") {
				return nil
			}
		}
	}
	return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device boot media authority is unavailable", Fields: []diagnostic.Field{{Label: "device ID", Value: m.DeviceID}, {Label: "port", Value: m.Port}, {Label: "target machine", Value: volume.OwnerTargetID}}}
}

// ValidateMediaBoot resolves both BMC and device selections through the same
// catalog, then applies the owner's current authority and attachment policy.
func (s *Store) ValidateMediaBoot(ctx context.Context, target string, selection domain.MediaBootSelection) (domain.Volume, error) {
	return readStore(ctx, s, func(r sqlRunner) (domain.Volume, error) {
		volumes, err := listVolumes(ctx, r)
		if err != nil {
			return domain.Volume{}, err
		}
		for _, v := range volumes {
			if v.ID != selection.MediaID {
				continue
			}
			if v.Phase != domain.VolumeReady {
				return domain.Volume{}, mediaPhaseError(v)
			}
			if err := bootselection.ValidateMedia(domain.Machine{ID: target, Name: target, Volumes: []domain.VolumeAttachment{v.BootAttachment()}}, selection); err != nil {
				return domain.Volume{}, err
			}
			if v.OwnerDevice != nil {
				if err := validateDeviceMediaOwner(ctx, r, v); err != nil {
					return domain.Volume{}, err
				}
			} else {
				if v.AttachedMachineID != target {
					return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "selected boot media is no longer inserted", Fields: []diagnostic.Field{{Label: "machine", Value: target}, {Label: "media ID", Value: selection.MediaID}}, Hint: "insert the selected media again or clear the pending boot selection"}
				}
				var bound bool
				if err := r.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM power_bindings WHERE bmc_machine_id=? AND target_machine_id=?)`, selection.BMCID, target).Scan(&bound); err != nil {
					return domain.Volume{}, err
				}
				if !bound {
					return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "BMC media authority is unavailable"}
				}
			}
			return v, nil
		}
		return domain.Volume{}, resourceLookupError("virtual media", selection.MediaID, "ID", "volume list", identifier.ErrNotFound)
	})
}

// BeginDeviceMediaVolumeRemoval runs under the target operation claim. Cleanup
// can remove revoked ownership, but cannot remove an active runtime's backing file.
func (s *Store) BeginDeviceMediaVolumeRemoval(ctx context.Context, target, id string) (domain.Volume, error) {
	var selected domain.Volume
	err := s.write(ctx, "register device media deletion intent", func(r *sql.Conn) error {
		volumes, err := listVolumes(ctx, r)
		if err != nil {
			return err
		}
		for _, v := range volumes {
			if v.ID != id || v.OwnerDevice == nil || v.OwnerTargetID != target {
				continue
			}
			var stopped bool
			if err := r.QueryRowContext(ctx, `SELECT state = 'stopped'
                AND NOT EXISTS(SELECT 1 FROM machine_runtimes WHERE machine_id = machines.id)
                AND NOT EXISTS(SELECT 1 FROM machine_boot_intents WHERE machine_id = machines.id)
                FROM machines WHERE id = ?`, target).Scan(&stopped); err != nil {
				return err
			}
			if !stopped || v.AttachedMachineID != "" {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "device boot media cannot be removed while its target is active", Fields: []diagnostic.Field{{Label: "target machine", Value: target}, {Label: "volume", Value: id}}}
			}
			if _, err := r.ExecContext(ctx, `UPDATE volumes SET phase = 'deleting' WHERE id = ?`, id); err != nil {
				return err
			}
			v.Phase = domain.VolumeDeleting
			selected = v
			return nil
		}
		return resourceLookupError("device boot media", id, "ID", "volume list", identifier.ErrNotFound)
	})
	return selected, err
}
