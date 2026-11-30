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

func savePrimaryDiskAttachment(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if err := domain.ValidateDiskController(machine.Name, "primary disk", machine.PrimaryDisk.Controller); err != nil {
		return err
	}
	if _, err := r.ExecContext(ctx, "DELETE FROM machine_primary_disk_attachments WHERE machine_id = ?", machine.ID); err != nil {
		return fmt.Errorf("remove primary disk attachment: %w", err)
	}
	if machine.PrimaryDisk.Controller == "" {
		return nil
	}
	if _, err := r.ExecContext(ctx, "INSERT INTO machine_primary_disk_attachments (machine_id, controller) VALUES (?, ?)", machine.ID, machine.PrimaryDisk.Controller); err != nil {
		return fmt.Errorf("save primary disk attachment: %w", err)
	}
	return nil
}

func loadPrimaryDiskAttachment(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	err := r.QueryRowContext(ctx, "SELECT controller FROM machine_primary_disk_attachments WHERE machine_id = ?", machine.ID).Scan(&machine.PrimaryDisk.Controller)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load primary disk attachment: %w", err)
	}
	if err := domain.ValidateDiskController(machine.Name, "primary disk", machine.PrimaryDisk.Controller); err != nil {
		return stateDecodeError(err)
	}
	return nil
}
