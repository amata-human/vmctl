// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
)

const networkPairProtocolMigrationVersion = 11

func stateMigrationProvider(db *sql.DB, migrationFS fs.FS) (*goose.Provider, error) {
	migration := goose.NewGoMigration(networkPairProtocolMigrationVersion, &goose.GoFunc{RunTx: addNetworkPairProtocolVersion}, nil)
	migration.Source = "00011_network_pair_protocol_version.go"
	media := goose.NewGoMigration(51, &goose.GoFunc{RunTx: migrateMediaOwners}, nil)
	media.Source = "00051_media_owners.go"
	legacyKeys := goose.NewGoMigration(57, &goose.GoFunc{RunTx: migrateLegacyStackKeys}, nil)
	legacyKeys.Source = "00057_legacy_stack_keys.go"
	defaultKey := goose.NewGoMigration(58, &goose.GoFunc{RunTx: migrateDefaultKey}, nil)
	defaultKey.Source = "00058_default_key.go"
	disk := goose.NewGoMigration(59, &goose.GoFunc{RunTx: migrateDiskAttachments}, nil)
	disk.Source = "00059_disk_attachments.go"
	checkpoint := goose.NewGoMigration(60, &goose.GoFunc{RunTx: migrateCheckpointCompatibility}, nil)
	checkpoint.Source = "00060_checkpoint_boot.go"
	return goose.NewProvider(goose.DialectSQLite3, db, migrationFS, goose.WithGoMigrations(migration, media, legacyKeys, defaultKey, disk, checkpoint))
}

// addNetworkPairProtocolVersion repairs state created while migration 10 was
// still under development. That draft created the network-oriented pair tables
// without recording whether a row came from the v1 stack protocol or the v2
// network protocol. Canonical migration-10 state already has the column, so the
// forward migration is intentionally a no-op there.
func addNetworkPairProtocolVersion(ctx context.Context, tx *sql.Tx) error {
	present, err := tableColumnExists(ctx, tx, "network_pairs", "protocol_version")
	if err != nil {
		return fmt.Errorf("inspect network pair protocol column: %w", err)
	}
	if present {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE network_pairs
ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 1 CHECK (protocol_version IN (1, 2))`); err != nil {
		return fmt.Errorf("add network pair protocol column: %w", err)
	}
	// A completed v2 exchange records both remote network identity fields. Be
	// conservative for ambiguous pending rows and migrated v1 stack pairs: they
	// remain v1 and must be recreated before privileged reconciliation.
	if _, err := tx.ExecContext(ctx, `UPDATE network_pairs
SET protocol_version = 2
WHERE local_network_id IS NOT NULL
  AND remote_network_id IS NOT NULL
  AND remote_network_name <> ''
  AND (SELECT count(*) FROM network_pair_segments segment WHERE segment.pair_id = network_pairs.id) = 1`); err != nil {
		return fmt.Errorf("classify network pair protocol: %w", err)
	}
	return nil
}

func tableColumnExists(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&count)
	return count != 0, err
}
