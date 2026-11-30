// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStoreCreatesDurableConsistentBackupBeforeMigration(t *testing.T) {
	sourceDir := t.TempDir()
	dir := t.TempDir()
	source := openStoreAtMigrationVersion(t, sourceDir, latestSchemaVersion-1)
	if _, err := source.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`PRAGMA wal_autocheckpoint = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO networks
(id, name, bridge, mtu, created_at, stack, namespace_pid)
VALUES ('network-id', 'lab', 'vmblab', 1500, '2026-08-24T00:00:00Z', '', 0)`); err != nil {
		t.Fatal(err)
	}
	walInfo, err := os.Stat(filepath.Join(sourceDir, databaseName+"-wal"))
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("source WAL = %#v, %v, want committed content", walInfo, err)
	}
	for _, name := range []string{databaseName, databaseName + "-wal"} {
		payload, err := os.ReadFile(filepath.Join(sourceDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	store := MustNew(dir)
	network, err := store.ResolveNetwork(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	if network.ID != "network-id" {
		t.Fatalf("migrated network = %#v", network)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	backups := migrationBackups(t, dir, latestSchemaVersion-1, latestSchemaVersion)
	if len(backups) != 1 {
		t.Fatalf("migration backups = %v, want exactly one", backups)
	}
	info, err := os.Stat(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("migration backup mode = %o, want 0600", info.Mode().Perm())
	}
	if err := verifyMigrationBackup(t.Context(), backups[0], latestSchemaVersion-1); err != nil {
		t.Fatalf("verify migration backup: %v", err)
	}
	backupDB, err := openReadOnlyTestDatabase(t.Context(), backups[0])
	if err != nil {
		t.Fatal(err)
	}
	var backedUpNetwork string
	if err := backupDB.QueryRow(`SELECT name FROM networks WHERE id = 'network-id'`).Scan(&backedUpNetwork); err != nil {
		t.Fatal(err)
	}
	if backedUpNetwork != "lab" {
		t.Fatalf("backed-up network = %q, want lab", backedUpNetwork)
	}
	if err := backupDB.Close(); err != nil {
		t.Fatal(err)
	}
	if temporary, err := filepath.Glob(filepath.Join(dir, ".state.db.pre-migration-*")); err != nil || len(temporary) != 0 {
		t.Fatalf("temporary migration artifacts = %v, %v, want none", temporary, err)
	}

	reopened := MustNew(dir)
	if _, err := reopened.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if after := migrationBackups(t, dir, latestSchemaVersion-1, latestSchemaVersion); len(after) != 1 {
		t.Fatalf("migration backups after current-schema reopen = %v, want original backup only", after)
	}
}

func TestFreshStoreDoesNotCreateMigrationBackup(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	if _, err := store.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(dir, "state.db.pre-migration-*.db"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 0 {
		t.Fatalf("fresh store migration backups = %v, want none", backups)
	}
}

func TestMigrationDoesNotStartWhenBackupFails(t *testing.T) {
	dir := t.TempDir()
	source := openStoreAtMigrationVersion(t, dir, latestSchemaVersion-1)
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	backupFailure := syscall.ENOSPC
	backupPath := filepath.Join(dir, ".state.db.pre-migration-v19-to-v20-test.db.tmp")
	store := MustNew(dir)
	var receivedSource, receivedTarget int64
	store.backupMigration = func(sourceVersion, targetVersion int64) (string, error) {
		receivedSource, receivedTarget = sourceVersion, targetVersion
		return "", migrationBackupError("copy consistent SQLite state", backupPath, sourceVersion, targetVersion, backupFailure)
	}
	_, err := store.List(t.Context())
	want := fmt.Sprintf("state database migration backup failed\n"+
		"  backup path: %s\n"+
		"  source schema version: %d\n"+
		"  target schema version: %d\n"+
		"  stage: copy consistent SQLite state\n"+
		"  reason: filesystem is full\n"+
		"  hint: correct the state filesystem problem and retry; migration was not started",
		backupPath, latestSchemaVersion-1, latestSchemaVersion)
	if err == nil || !errors.Is(err, backupFailure) || err.Error() != want {
		t.Fatalf("List() error = %q, want %q", err, want)
	}
	if receivedSource != latestSchemaVersion-1 || receivedTarget != latestSchemaVersion {
		t.Fatalf("backup versions = %d to %d, want %d to %d", receivedSource, receivedTarget, latestSchemaVersion-1, latestSchemaVersion)
	}

	unchanged, err := openReadOnlyTestDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	version, err := readStoredSchemaVersion(t.Context(), unchanged)
	if err != nil {
		t.Fatal(err)
	}
	if version != latestSchemaVersion-1 {
		t.Fatalf("schema version after backup failure = %d, want %d", version, latestSchemaVersion-1)
	}
	if err := unchanged.Close(); err != nil {
		t.Fatal(err)
	}
}

func openStoreAtMigrationVersion(t *testing.T, dir string, version int64) *sql.DB {
	t.Helper()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		closeTestResource(t, db)
		t.Fatal(err)
	}
	provider, err := stateMigrationProvider(db, migrationFS)
	if err != nil {
		closeTestResource(t, db)
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), version); err != nil {
		closeTestResource(t, db)
		t.Fatal(err)
	}
	return db
}

func openReadOnlyTestDatabase(ctx context.Context, path string) (*sql.DB, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?mode=ro&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func migrationBackups(t *testing.T, dir string, sourceVersion, targetVersion int) []string {
	t.Helper()
	pattern := filepath.Join(dir, fmt.Sprintf("state.db.pre-migration-v%d-to-v%d-*.db", sourceVersion, targetVersion))
	backups, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return backups
}
