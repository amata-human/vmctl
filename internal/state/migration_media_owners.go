// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

//go:embed media_owners.sql
var mediaOwnerSchema string

// migrateMediaOwners preserves released BMC media and ordinary volumes. The
// unmerged sidecar draft used schema 50 too; refuse its active uploads rather
// than silently interpreting their ownership-free SQL rows as writable data.
func migrateMediaOwners(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, path FROM volumes
WHERE NOT EXISTS (SELECT 1 FROM media_volumes WHERE volume_id = volumes.id)`)
	if err != nil {
		return fmt.Errorf("inspect media ownership before migration: %w", err)
	}
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return closeRows(err, rows)
		}
		if filepath.Base(path) == "disk.raw" && filepath.Base(filepath.Dir(path)) == "media" &&
			filepath.Base(filepath.Dir(filepath.Dir(path))) == id &&
			filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path)))) == "volumes" {
			return closeRows(&diagnostic.Error{Code: diagnostic.CodeConflict,
				Summary: "unmerged file-backed media must be cleaned up before migration",
				Fields:  []diagnostic.Field{{Label: "volume", Value: id}, {Label: "storage path", Value: path}},
				Hint:    "use the matching preview vm to remove its test stacks and media, then retry; the database has not been changed"}, rows)
		}
	}
	if err := rows.Err(); err != nil {
		return closeRows(err, rows)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close media migration inspection: %w", err)
	}
	if _, err := tx.ExecContext(ctx, mediaOwnerSchema); err != nil {
		return fmt.Errorf("migrate shared media ownership: %w", err)
	}
	return nil
}
