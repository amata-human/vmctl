// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

var errDatabaseDriverClose = errors.New("database driver close failed")
var errStateOwnership = errors.New("state ownership restoration failed")
var registerDatabaseCloseFailureDriver sync.Once

type databaseCloseFailureDriver struct{}

func (databaseCloseFailureDriver) Open(string) (driver.Conn, error) {
	return databaseCloseFailureConnection{}, nil
}

type databaseCloseFailureConnection struct{}

func (databaseCloseFailureConnection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not supported")
}

func (databaseCloseFailureConnection) Close() error { return errDatabaseDriverClose }

func (databaseCloseFailureConnection) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported")
}

func TestInitializeRestoresSudoOwnershipUsingLocalDirectoryDescriptor(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	store.resolveSudoOwner = func() (sudoOwner, bool, error) {
		return sudoOwner{uid: os.Geteuid(), gid: os.Getegid()}, true, nil
	}
	var chowned []string
	store.chownFile = func(file *os.File, _, _ int) error {
		chowned = append(chowned, filepath.Base(file.Name()))
		return nil
	}
	if _, err := store.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTestResource(t, store) })

	wantRequired := map[string]bool{lockName: false, databaseName: false}
	for _, name := range chowned {
		if _, required := wantRequired[name]; required {
			wantRequired[name] = true
		}
	}
	if !wantRequired[lockName] || !wantRequired[databaseName] {
		t.Fatalf("initialization ownership restoration visited %v, want at least %s and %s", chowned, lockName, databaseName)
	}
}

func TestInitializeRetriesSudoOwnershipRestorationDuringFailureCleanup(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	store.resolveSudoOwner = func() (sudoOwner, bool, error) {
		return sudoOwner{uid: os.Geteuid(), gid: os.Getegid()}, true, nil
	}
	chowns := make(map[string]int)
	store.chownFile = func(file *os.File, _, _ int) error {
		name := filepath.Base(file.Name())
		chowns[name]++
		if name == lockName && chowns[name] == 1 {
			return errStateOwnership
		}
		return nil
	}

	_, err := store.List(t.Context())
	if !errors.Is(err, errStateOwnership) {
		t.Fatalf("List() error = %v, want ownership cause", err)
	}
	if chowns[lockName] != 2 {
		t.Fatalf("state lock ownership attempts = %d, want initialization and failure-cleanup attempts", chowns[lockName])
	}
}

func TestStoreCloseRetainsOwnershipFailureAfterDatabaseCloseFailure(t *testing.T) {
	db := openDatabaseCloseFailure(t)
	dir := t.TempDir()
	for _, name := range []string{databaseName, lockName} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.Open(filepath.Join(dir, lockName))
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{
		dir: dir, db: db, directory: directory, lock: lock,
		resolveSudoOwner: func() (sudoOwner, bool, error) {
			return sudoOwner{uid: os.Geteuid(), gid: os.Getegid()}, true, nil
		},
		chownFile: func(*os.File, int, int) error { return errStateOwnership },
	}

	err = store.Close()
	if !errors.Is(err, errDatabaseDriverClose) || !errors.Is(err, errStateOwnership) {
		t.Fatalf("Close() error = %v, want database-close and ownership causes", err)
	}
}

func TestStoreCloseRetainsEveryCleanupFailure(t *testing.T) {
	db := openDatabaseCloseFailure(t)

	dir := t.TempDir()
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, lockName)
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	store := &Store{dir: dir, db: db, directory: directory, lock: lock}
	err = store.Close()
	if !errors.Is(err, errDatabaseDriverClose) {
		t.Fatalf("Close() error = %v, want database close cause", err)
	}
	structured := diagnostic.Primary(err)
	if structured == nil {
		t.Fatalf("Close() error = %v, want structured diagnostic", err)
	}
	if len(structured.Related) != 2 {
		t.Fatalf("Close() related failures = %d, want directory and lock close failures", len(structured.Related))
	}
	wantFields := []diagnostic.Field{
		{Label: "expected path", Value: filepath.Join(dir, databaseName)},
		{Label: "stage", Value: "close database"},
		{Label: "reason", Value: "database is unavailable"},
	}
	if !reflect.DeepEqual(structured.Fields, wantFields) {
		t.Fatalf("Close() fields = %#v, want %#v", structured.Fields, wantFields)
	}
}

func openDatabaseCloseFailure(t *testing.T) *sql.DB {
	t.Helper()
	const driverName = "vm-state-close-failure"
	registerDatabaseCloseFailureDriver.Do(func() { sql.Register(driverName, databaseCloseFailureDriver{}) })
	db, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}
