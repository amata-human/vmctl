// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func saveMachineHardware(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	layout := machine.Hardware
	if machine.Runtime != nil && machine.Runtime.Hardware != nil {
		layout = machine.Runtime.Hardware
	}
	if layout == nil {
		return nil
	}
	encoded, err := encodeOptionalJSON(layout)
	if err != nil {
		return fmt.Errorf("encode machine hardware: %w", err)
	}
	if _, err := r.ExecContext(ctx, `INSERT INTO machine_hardware(machine_id,layout) VALUES(?,?) ON CONFLICT(machine_id) DO UPDATE SET layout=excluded.layout`, machine.ID, encoded); err != nil {
		return fmt.Errorf("save machine hardware: %w", err)
	}
	return nil
}
func loadMachineHardware(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	var value sql.NullString
	err := r.QueryRowContext(ctx, "SELECT layout FROM machine_hardware WHERE machine_id = ?", machine.ID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load machine hardware: %w", err)
	}
	if err := decodeOptionalJSON(value, &machine.Hardware); err != nil {
		return stateDecodeError(fmt.Errorf("decode machine hardware: %w", err))
	}
	return nil
}
