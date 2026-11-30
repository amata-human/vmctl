// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func migrateDiskAttachments(ctx context.Context, tx *sql.Tx) error {
	disk, err := tableColumnExists(ctx, tx, "machines", "disk_model")
	if err != nil {
		return fmt.Errorf("inspect disk model column: %w", err)
	}
	media, err := tableColumnExists(ctx, tx, "machine_volume_attachments", "media_slot")
	if err != nil {
		return fmt.Errorf("inspect media slot column: %w", err)
	}
	if !media && !disk {
		return fmt.Errorf("missing media_slot without preview disk_model schema")
	}
	if disk {
		var invalid int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM machines WHERE disk_model IS NULL OR disk_model NOT IN ('','virtio-blk-pci','nvme')`).Scan(&invalid); err != nil {
			return fmt.Errorf("validate existing disk models: %w", err)
		}
		if invalid != 0 {
			return fmt.Errorf("existing disk_model column contains %d unsupported values", invalid)
		}
	}
	// The NVMe preview used version 52 before main assigned it to media slots.
	// Replay that migration's Up section only when its column is missing.
	if !media {
		data, err := migrationFiles.ReadFile("migrations/00052_media_slots.sql")
		if err != nil {
			return fmt.Errorf("read media slot migration: %w", err)
		}
		up, _, ok := strings.Cut(string(data), "-- +goose Down")
		if !ok {
			return fmt.Errorf("media slot migration has no Down boundary")
		}
		if _, err := tx.ExecContext(ctx, up); err != nil {
			return fmt.Errorf("repair preview media slots: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE machine_primary_disk_attachments (
 machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
 controller TEXT NOT NULL CHECK (controller IN ('','virtio-blk-pci','nvme'))
)`); err != nil {
		return fmt.Errorf("create primary disk attachments: %w", err)
	}
	if disk {
		if _, err := tx.ExecContext(ctx, `INSERT INTO machine_primary_disk_attachments (machine_id, controller) SELECT id, disk_model FROM machines`); err != nil {
			return fmt.Errorf("migrate preview primary disk attachments: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE machines DROP COLUMN disk_model`); err != nil {
			return fmt.Errorf("remove preview disk model: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE machine_volume_attachments ADD COLUMN controller TEXT NOT NULL DEFAULT '' CHECK (controller IN ('','virtio-blk-pci','nvme'))`); err != nil {
		return fmt.Errorf("add volume attachment controllers: %w", err)
	}
	return nil
}
