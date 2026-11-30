// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
)

// Add checkpoint boot fields after the keys-table migrations.
// Keep this idempotent for databases that already contain preview checkpoint fields.
func migrateCheckpointCompatibility(ctx context.Context, tx *sql.Tx) error {
	for _, c := range []struct{ table, name, definition string }{
		{"machine_boot_intents", "restore_execution", "TEXT NOT NULL DEFAULT ''"},
		{"machine_boot_intents", "leave_paused", "INTEGER NOT NULL DEFAULT 0"},
	} {
		exists, err := tableColumnExists(ctx, tx, c.table, c.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+c.table+" ADD COLUMN "+c.name+" "+c.definition); err != nil {
				return fmt.Errorf("add %s.%s: %w", c.table, c.name, err)
			}
		}
	}
	return nil
}
