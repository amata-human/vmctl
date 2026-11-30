// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func initializeSchema(ctx context.Context, db *sql.DB) error {
	return initializeSchemaAt(ctx, db, databaseName, nil)
}

func initializeSchemaAt(ctx context.Context, db *sql.DB, path string, backupMigration schemaMigrationBackup) error {
	var legacy, gooseTable int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&legacy); err != nil {
		return fmt.Errorf("inspect legacy state schema: %w", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'goose_db_version'`).Scan(&gooseTable); err != nil {
		return fmt.Errorf("inspect Goose state schema: %w", err)
	}
	var sourceVersion int64
	hasExistingSchema := legacy != 0 || gooseTable != 0
	if legacy != 0 && gooseTable == 0 {
		if err := db.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&sourceVersion); err != nil {
			return fmt.Errorf("read legacy state schema version: %w", err)
		}
		if sourceVersion != 1 {
			return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "legacy state database version is not supported", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "database version", Value: strconv.FormatInt(sourceVersion, 10)}, {Label: "supported legacy version", Value: "1"}}, Hint: "migrate the database with a compatible older vm version first"}
		}
	}
	if legacy == 0 && gooseTable == 0 {
		var otherTables int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&otherTables); err != nil {
			return fmt.Errorf("inspect empty state database: %w", err)
		}
		if otherTables != 0 {
			return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "state database schema is not recognized", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "problem", Value: "migration history is missing"}}, Hint: "restore the database from a compatible vm installation"}
		}
	}
	migrationFS, err := migrations()
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "this vm executable is incomplete", Fields: []diagnostic.Field{{Label: "missing component", Value: "embedded state migrations"}}, Hint: "reinstall or rebuild vm", Cause: err}
	}
	provider, err := stateMigrationProvider(db, migrationFS)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "this vm executable is incomplete", Fields: []diagnostic.Field{{Label: "missing component", Value: "embedded state migrations"}}, Hint: "reinstall or rebuild vm", Cause: err}
	}
	sources := provider.ListSources()
	if len(sources) == 0 {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "this vm executable is incomplete", Fields: []diagnostic.Field{{Label: "missing component", Value: "embedded state migrations"}}, Hint: "reinstall or rebuild vm"}
	}
	targetVersion := sources[len(sources)-1].Version
	if gooseTable != 0 {
		sourceVersion, err = provider.GetDBVersion(ctx)
		if err != nil {
			return fmt.Errorf("read state database migration version: %w", err)
		}
	}
	if sourceVersion > targetVersion {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "state database schema is newer than this vm version",
			Fields: []diagnostic.Field{
				{Label: "source", Value: path},
				{Label: "database version", Value: strconv.FormatInt(sourceVersion, 10)},
				{Label: "supported version", Value: strconv.FormatInt(targetVersion, 10)},
			},
			Hint: "use a compatible newer vm version or restore the matching pre-migration backup while the daemon is stopped",
		}
	}
	backupPath := ""
	if hasExistingSchema && sourceVersion < targetVersion && backupMigration != nil {
		backupPath, err = backupMigration(sourceVersion, targetVersion)
		if err != nil {
			return err
		}
	}
	if _, err := provider.Up(ctx); err != nil {
		fields := []diagnostic.Field{{Label: "source", Value: path}, {Label: "target version", Value: strconv.FormatInt(targetVersion, 10)}}
		if backupPath != "" {
			fields = append(fields, diagnostic.Field{Label: "migration backup", Value: backupPath})
		}
		failure := &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "state database migration failed", Fields: fields, Hint: "preserve the database and retry with a compatible vm version", Cause: err}
		if detail := diagnostic.Primary(err); detail != nil {
			failure.Code = detail.Code
			failure.Fields = append(failure.Fields, diagnostic.Field{Label: "problem", Value: detail.Summary})
			failure.Fields = append(failure.Fields, detail.Fields...)
			if detail.Hint != "" {
				failure.Hint = detail.Hint
			}
		}
		return failure
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("read state database migration version: %w", err)
	}
	if version != targetVersion {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "state database migration is incomplete", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "observed version", Value: strconv.FormatInt(version, 10)}, {Label: "expected version", Value: strconv.FormatInt(targetVersion, 10)}}, Hint: "preserve the database and retry with a compatible vm version"}
	}
	return nil
}
