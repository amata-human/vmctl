// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

func TestLegacyKeysImportedWithoutGuestAccess(t *testing.T) {
	for _, draft := range []bool{false, true} {
		t.Run(map[bool]string{false: "canonical", true: "draft-checkpoint"}[draft], func(t *testing.T) {
			dir := t.TempDir()
			old, err := identity.Ensure(t.Context(), filepath.Join(dir, "ssh"))
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(old.PrivateKeyPath)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := identity.ImportKey(old.PrivateKeyPath)
			if err != nil {
				t.Fatal(err)
			}
			db := openStoreAtMigrationVersion(t, dir, 55)
			if draft {
				for _, q := range []string{"ALTER TABLE machine_boot_intents ADD COLUMN restore_execution TEXT NOT NULL DEFAULT ''", "ALTER TABLE machine_boot_intents ADD COLUMN leave_paused INTEGER NOT NULL DEFAULT 0", "INSERT INTO goose_db_version(version_id,is_applied) VALUES(56,1)"} {
					if _, err := db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, name := range []string{"one", "two"} {
				if _, err := db.Exec("INSERT INTO stack_registrations VALUES (?, '', '', '[]', '2026-11-15T00:00:00Z', '2026-11-15T00:00:00Z')", name); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s := MustNew(dir)
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			for _, name := range []string{"one", "two"} {
				reg, err := s.StackRegistration(t.Context(), name)
				if err != nil {
					t.Fatal(err)
				}
				if reg.SSHKeyID != imported.ID {
					t.Fatal("legacy stack did not retain global key")
				}
				got, err := s.GuestSSHIdentity(t.Context(), domain.Machine{Stack: name, State: domain.MachineStopped})
				if err != nil {
					t.Fatal(err)
				}
				if err := identity.SamePublicKey(old.PublicKey, got.PublicKey); err != nil {
					t.Fatal(err)
				}
			}
			after, err := os.ReadFile(old.PrivateKeyPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("global private key changed")
			}
			fresh, err := s.PrepareStackKey(t.Context(), "new")
			if err != nil {
				t.Fatal(err)
			}
			if fresh.ID == imported.ID {
				t.Fatal("new stack reused legacy key")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reg, err := s.StackRegistration(t.Context(), "one")
			if err != nil || reg.SSHKeyID != imported.ID {
				t.Fatalf("reopen changed binding: %v", err)
			}
		})
	}
}

func TestLegacyKeyMigrationMissingKeyDoesNotGenerateReplacement(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 56)
	if _, err := db.Exec("INSERT INTO stack_registrations VALUES ('legacy','','','[]','2026-11-15T00:00:00Z','2026-11-15T00:00:00Z',NULL)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := MustNew(dir)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := s.StackRegistration(t.Context(), "legacy"); err == nil {
		t.Fatal("migration succeeded without existing key")
	}
	if _, err := os.Stat(filepath.Join(dir, "ssh", "identity")); !os.IsNotExist(err) {
		t.Fatalf("replacement key generated: %v", err)
	}
}

func TestLegacyMigrationPreservesDedicatedKeys(t *testing.T) {
	dir := t.TempDir()
	old, err := identity.Ensure(t.Context(), filepath.Join(dir, "ssh"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := identity.ImportKey(old.PrivateKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	dedicated, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	db := openStoreAtMigrationVersion(t, dir, 56)
	if _, err := db.Exec("INSERT INTO keys(id,seed) VALUES(?,?)", dedicated.ID, dedicated.Seed); err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]any{"legacy": nil, "dedicated": dedicated.ID} {
		if _, err := db.Exec("INSERT INTO stack_registrations VALUES (?, '', '', '[]', '2026-11-15T00:00:00Z', '2026-11-15T00:00:00Z',?)", name, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := MustNew(dir)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	for name, key := range map[string]identity.Key{"legacy": legacy, "dedicated": dedicated} {
		reg, err := s.StackRegistration(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if reg.SSHKeyID != key.ID {
			t.Fatalf("wrong key for %s", name)
		}
		got, err := s.Key(t.Context(), key.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Seed, key.Seed) {
			t.Fatalf("key material changed for %s", name)
		}
	}
}
