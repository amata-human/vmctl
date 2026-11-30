// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestStoreRetriesThenReportsPersistentCorruptRead(t *testing.T) {
	dir := t.TempDir()
	createEmptyTestStore(t, dir)
	databasePath := filepath.Join(dir, databaseName)
	mutateDatabaseSchema(t, databasePath, `UPDATE sqlite_schema SET rootpage = 0
WHERE name = 'sqlite_autoindex_image_versions_1'`)

	_, err := MustNew(dir).ListImages(t.Context())
	want := "saved state is corrupt\n" +
		"  operation: read records\n" +
		"  state database: " + databasePath + "\n" +
		"  hint: stop vm operations, preserve the database, and restore a verified backup before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("ListImages() error = %q, want %q", err, want)
	}
	if !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
		t.Fatalf("ListImages() classification = %v, want corrupt", err)
	}
}

func TestStoreRejectsDatabaseFailingQuickCheck(t *testing.T) {
	dir := t.TempDir()
	createEmptyTestStore(t, dir)
	databasePath := filepath.Join(dir, databaseName)
	mutateDatabaseSchema(t, databasePath,
		`DELETE FROM sqlite_schema WHERE name = 'image_versions_name'`)

	_, err := MustNew(dir).ListImages(t.Context())
	want := "saved state is corrupt\n" +
		"  operation: check integrity\n" +
		"  state database: " + databasePath + "\n" +
		"  integrity check: failed\n" +
		"  hint: stop vm operations, preserve the database, and restore a verified backup before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("ListImages() error = %q, want %q", err, want)
	}
	if !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
		t.Fatalf("ListImages() classification = %v, want corrupt", err)
	}
}

func createEmptyTestStore(t *testing.T, dir string) {
	t.Helper()
	store := MustNew(dir)
	if _, err := store.ListImages(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func mutateDatabaseSchema(t *testing.T, databasePath, statement string) {
	t.Helper()
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA writable_schema = ON`); err != nil {
		t.Fatal(errors.Join(err, db.Close()))
	}
	result, err := db.Exec(statement)
	if err != nil {
		t.Fatal(errors.Join(err, db.Close()))
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		t.Fatalf("corrupted schema rows = %d, %v; want 1", changed, err)
	}
	if _, err := db.Exec(`PRAGMA writable_schema = OFF`); err != nil {
		t.Fatal(errors.Join(err, db.Close()))
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}
