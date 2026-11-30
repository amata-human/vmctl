// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"

	"github.com/NVIDIA/vmctl/internal/identity"
)

// Import the old file once. After migration the database owns the default key;
// SSH private files are only disposable client caches.
func migrateDefaultKey(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE keys ADD COLUMN "default" BOOLEAN NOT NULL DEFAULT FALSE CHECK("default" IN (0,1))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX keys_one_default ON keys("default") WHERE "default"=TRUE`); err != nil {
		return err
	}
	key, err := legacyMigrationKey(ctx, tx, false)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO keys(id,seed) VALUES(?,?) ON CONFLICT(id) DO NOTHING", key.ID, key.Seed); err != nil {
		return err
	}
	var stored []byte
	if err := tx.QueryRowContext(ctx, "SELECT seed FROM keys WHERE id=?", key.ID).Scan(&stored); err != nil {
		return err
	}
	if err := (identity.Key{ID: key.ID, Seed: stored}).Validate(); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE keys SET "default"=TRUE WHERE id=?`, key.ID)
	return err
}
