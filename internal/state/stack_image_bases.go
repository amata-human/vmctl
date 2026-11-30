// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"reflect"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// RepairStackCheckpoint repairs image provenance and missing device authority atomically.
// Callers hold stack and machine operation claims and verify the image contents.
func (s *Store) RepairStackCheckpoint(ctx context.Context, stack string, expected []domain.Machine, parents map[string]domain.Image, devices []domain.VirtualDevice, bindings []domain.PowerBinding, imageReferences map[string]string) error {
	return s.write(ctx, "repair stack image provenance", func(c *sql.Conn) error {
		if err := rejectStackTeardown(ctx, c, stack); err != nil {
			return err
		}
		all, err := listMachines(ctx, c)
		if err != nil {
			return err
		}
		want := map[string]domain.Machine{}
		for _, m := range expected {
			want[m.ID] = m
		}
		conflict := func() error {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack image provenance changed during repair", Fields: []diagnostic.Field{{Label: "stack", Value: stack}}, Hint: "retry after other stack operations finish"}
		}
		for _, m := range all {
			if m.Stack != stack {
				continue
			}
			old, ok := want[m.ID]
			parent, hasParent := parents[m.ID]
			if !ok || !hasParent || m.Name != old.Name || m.Image != old.Image || m.Arch != old.Arch || m.DiskPath != old.DiskPath || m.State != old.State || m.BackingImageHash != old.BackingImageHash || (m.BackingImageHash != "" && m.BackingImageHash != parent.Hash) {
				return conflict()
			}
			delete(want, m.ID)
			m.BackingImageID, m.BackingImageHash = parent.ID, parent.Hash
			if ref, ok := imageReferences[m.ID]; ok {
				m.Image = ref
			}
			if err := updateMachine(ctx, c, m.ID, m); err != nil {
				return err
			}
		}
		if len(want) != 0 {
			return conflict()
		}
		currentDevices, err := listDevices(ctx, c)
		if err != nil {
			return err
		}
		wantedDevices := map[string]domain.VirtualDevice{}
		for _, d := range devices {
			wantedDevices[d.ID] = d
		}
		for _, d := range currentDevices {
			if d.Stack != stack {
				continue
			}
			expected, ok := wantedDevices[d.ID]
			if !ok || d.Phase != "ready" || !reflect.DeepEqual(d, expected) {
				return conflict()
			}
			delete(wantedDevices, d.ID)
		}
		if len(wantedDevices) != 0 {
			return conflict()
		}
		if len(devices) != 0 {
			epoch, err := identifier.New()
			if err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, `UPDATE virtual_devices SET lifecycle_epoch=? WHERE stack=? AND lifecycle_epoch=''`, epoch, stack); err != nil {
				return err
			}
		}

		members := map[string]bool{}
		for _, m := range expected {
			members[m.ID] = true
		}
		for _, binding := range bindings {
			if !members[binding.BMCMachineID] || !members[binding.TargetMachineID] || binding.BMCMachineID == binding.TargetMachineID {
				return conflict()
			}
			var conflicts int
			if err := c.QueryRowContext(ctx, `SELECT COUNT(*) FROM power_bindings WHERE (bmc_machine_id=? OR target_machine_id=?) AND NOT (bmc_machine_id=? AND target_machine_id=?)`, binding.BMCMachineID, binding.TargetMachineID, binding.BMCMachineID, binding.TargetMachineID).Scan(&conflicts); err != nil {
				return err
			}
			if conflicts != 0 {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "checkpoint conflicts with an existing BMC power relationship", Fields: []diagnostic.Field{{Label: "BMC machine ID", Value: binding.BMCMachineID}, {Label: "target machine ID", Value: binding.TargetMachineID}}}
			}
			now := formatTime(time.Now().UTC())
			if _, err := c.ExecContext(ctx, `INSERT INTO power_bindings (bmc_machine_id,target_machine_id,created_at,updated_at) VALUES (?,?,?,?) ON CONFLICT(bmc_machine_id) DO NOTHING`, binding.BMCMachineID, binding.TargetMachineID, now, now); err != nil {
				return fmt.Errorf("repair BMC power relationship: %w", err)
			}
		}
		return nil
	})
}
