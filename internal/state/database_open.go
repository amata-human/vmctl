// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	sqlite3 "modernc.org/sqlite/lib"
)

func openDatabase(ctx context.Context, path string) (*sql.DB, error) {
	return openDatabaseAt(ctx, path, path, true)
}

func openDatabaseAt(ctx context.Context, accessPath, displayPath string, checkIntegrity bool) (*sql.DB, error) {
	dsn := "file:" + filepath.ToSlash(accessPath) + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, databaseOpenError(displayPath, err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		return nil, diagnostic.WithRelated(databaseOpenError(displayPath, err), db.Close())
	}
	if checkIntegrity {
		if err := verifyDatabaseIntegrity(ctx, db, displayPath); err != nil {
			return nil, diagnostic.WithRelated(err, db.Close())
		}
	}
	return db, nil
}

func databaseOpenError(path string, cause error) error {
	reason := normalizedDatabaseReason(cause)
	if reason == "database is corrupt" {
		return stateDatabaseCorruptionError(path, "open database", cause, nil)
	}
	code := diagnostic.CodeUnavailable
	if reason == "permission denied" {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: "state database cannot be opened", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "reason", Value: reason}}, Hint: "verify ownership and permissions for the state directory", Cause: cause}
}

func verifyDatabaseIntegrity(ctx context.Context, db *sql.DB, path string) error {
	rows, err := db.QueryContext(ctx, `PRAGMA quick_check(10)`)
	if err != nil {
		return databaseIntegrityCheckFailure(path, "run SQLite quick check", err)
	}
	var problems []string
	for rows.Next() {
		var problem string
		if err := rows.Scan(&problem); err != nil {
			readErr := databaseIntegrityCheckFailure(path, "read SQLite quick check result", err)
			return diagnostic.WithRelated(readErr, rows.Close())
		}
		problems = append(problems, problem)
	}
	if err := rows.Err(); err != nil {
		readErr := databaseIntegrityCheckFailure(path, "read SQLite quick check results", err)
		return diagnostic.WithRelated(readErr, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return databaseIntegrityCheckFailure(path, "close SQLite quick check results", err)
	}
	if len(problems) == 1 && problems[0] == "ok" {
		return nil
	}
	if len(problems) == 0 {
		problems = []string{"SQLite quick check returned no result"}
	}
	return stateDatabaseCorruptionError(path, "check integrity",
		fmt.Errorf("SQLite quick check reported inconsistent database state: %s", strings.Join(problems, "; ")), problems)
}

func databaseIntegrityCheckFailure(path, stage string, cause error) error {
	if isSQLiteCorruption(cause) {
		return stateDatabaseCorruptionError(path, "check integrity", cause, nil)
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "state database integrity could not be checked",
		Fields: []diagnostic.Field{{Label: "state database", Value: path}, {Label: "stage", Value: stage}},
		Hint:   "retry after the current vm operation finishes", Cause: cause,
	}
}

func stateDatabaseCorruptionError(path, operation string, cause error, problems []string) error {
	fields := []diagnostic.Field{{Label: "operation", Value: operation}, {Label: "state database", Value: path}}
	if len(problems) != 0 {
		fields = append(fields, diagnostic.Field{Label: "integrity check", Value: "failed"})
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeCorrupt, Summary: "saved state is corrupt", Fields: fields,
		Hint: "stop vm operations, preserve the database, and restore a verified backup before retrying", Cause: cause,
	}
}

func isSQLiteCorruption(err error) bool {
	type sqliteErrorCoder interface {
		Code() int
	}
	var sqliteError sqliteErrorCoder
	if !errors.As(err, &sqliteError) {
		return false
	}
	code := sqliteError.Code() & 0xff
	return code == sqlite3.SQLITE_CORRUPT || code == sqlite3.SQLITE_NOTADB
}
