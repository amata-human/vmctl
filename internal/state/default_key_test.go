// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultKeyMigrationSurvivesLegacyFileRemoval(t *testing.T) {
	dir := t.TempDir()
	old, err := identity.Ensure(t.Context(), filepath.Join(dir, "ssh"))
	if err != nil {
		t.Fatal(err)
	}
	db := openStoreAtMigrationVersion(t, dir, 57)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := MustNew(dir)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	key, err := s.DefaultKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.SamePublicKey(public, old.PublicKey); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "ssh")); err != nil {
		t.Fatal(err)
	}
	got, err := s.GuestSSHIdentity(t.Context(), domain.Machine{})
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.SamePublicKey(got.PublicKey, old.PublicKey); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old.PrivateKeyPath); !os.IsNotExist(err) {
		t.Fatalf("legacy file recreated: %v", err)
	}
}
func TestKeysAllowOnlyOneDefault(t *testing.T) {
	db := openStoreAtMigrationVersion(t, t.TempDir(), 58)
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO keys(id,seed,"default") VALUES(?,?,TRUE)`, key.ID, key.Seed); err == nil {
		t.Fatal("accepted second default")
	}
	if _, err := db.Exec(`INSERT INTO keys(id,seed) VALUES(?,?)`, key.ID, key.Seed); err != nil {
		t.Fatal(err)
	}
	var isDefault bool
	if err := db.QueryRow(`SELECT "default" FROM keys WHERE id=?`, key.ID).Scan(&isDefault); err != nil {
		t.Fatal(err)
	}
	if isDefault {
		t.Fatal("new stack key became default")
	}
}

func TestDefaultKeyDoesNotFallBackToLegacyFile(t *testing.T) {
	dir := t.TempDir()
	s := MustNew(dir)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	first, err := s.DefaultKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A stale legacy file must never override the database after migration.
	legacy, err := identity.Ensure(t.Context(), filepath.Join(dir, "ssh"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GuestSSHIdentity(t.Context(), domain.Machine{})
	if err != nil {
		t.Fatal(err)
	}
	public, err := first.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.SamePublicKey(got.PublicKey, public); err != nil {
		t.Fatal(err)
	}
	if err := identity.SamePublicKey(got.PublicKey, legacy.PublicKey); err == nil {
		t.Fatal("used legacy file")
	}
}
