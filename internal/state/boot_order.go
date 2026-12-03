// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func saveMachineBootOrder(ctx context.Context, r sqlRunner, machine domain.Machine, replace bool) error {
	if err := domain.ValidateBootOrder(machine.Name, machine.BootOrder); err != nil {
		return err
	}
	// Inserts have no old setting to clear. An omitted default needs no
	// child-table write until a setting is explicitly registered.
	if replace {
		if _, err := r.ExecContext(ctx, "DELETE FROM machine_boot_order WHERE machine_id = ?", machine.ID); err != nil {
			return fmt.Errorf("remove machine default boot order: %w", err)
		}
	}
	for position, source := range machine.BootOrder {
		if _, err := r.ExecContext(ctx, "INSERT INTO machine_boot_order (machine_id, position, source) VALUES (?, ?, ?)", machine.ID, position, source); err != nil {
			return fmt.Errorf("save machine default boot order: %w", err)
		}
	}
	return nil
}

func loadMachineBootOrder(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	rows, err := r.QueryContext(ctx, "SELECT source FROM machine_boot_order WHERE machine_id = ? ORDER BY position", machine.ID)
	if err != nil {
		return fmt.Errorf("load machine default boot order: %w", err)
	}
	machine.BootOrder = nil
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return closeRows(err, rows)
		}
		machine.BootOrder = append(machine.BootOrder, source)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close machine default boot order: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read machine default boot order: %w", err)
	}
	if err := domain.ValidateBootOrder(machine.Name, machine.BootOrder); err != nil {
		return stateDecodeError(err)
	}
	return nil
}
