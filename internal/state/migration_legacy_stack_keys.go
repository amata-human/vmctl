// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
)

// Existing stacks share the existing global identity; only new stacks get new keys.
func migrateLegacyStackKeys(ctx context.Context, tx *sql.Tx) error {
	// Preview snapshot builds also used the keys migration version, without the keys table.
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS keys (id TEXT PRIMARY KEY, seed BLOB NOT NULL CHECK(length(seed)=32))`); err != nil {
		return err
	}
	present, err := tableColumnExists(ctx, tx, "stack_registrations", "ssh_key_id")
	if err != nil {
		return err
	}
	if !present {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE stack_registrations ADD COLUMN ssh_key_id TEXT REFERENCES keys(id)"); err != nil {
			return err
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM stack_registrations WHERE ssh_key_id IS NULL").Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		return nil
	}
	key, err := legacyMigrationKey(ctx, tx, true)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO keys(id,seed) VALUES(?,?) ON CONFLICT(id) DO NOTHING", key.ID, key.Seed); err != nil {
		return err
	}
	var seed []byte
	if err := tx.QueryRowContext(ctx, "SELECT seed FROM keys WHERE id=?", key.ID).Scan(&seed); err != nil {
		return err
	}
	if !bytes.Equal(seed, key.Seed) {
		return stateDecodeError(errors.New("existing SSH key ID contains different material"))
	}
	_, err = tx.ExecContext(ctx, "UPDATE stack_registrations SET ssh_key_id=? WHERE ssh_key_id IS NULL", key.ID)
	return err
}
