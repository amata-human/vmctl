// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestStackKeysPersistAndSelectGuestIdentity(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	a, err := s.PrepareStackKey(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.PrepareStackKey(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Fatal("independent stacks share a key")
	}
	for name, key := range map[string]identity.Key{"a": a, "b": b} {
		if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: name, SSHKeyID: key.ID}); err != nil {
			t.Fatal(err)
		}
	}
	// A stale prepared plan must not rotate an already-bound stack key.
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "a", SSHKeyID: b.ID}); err == nil {
		t.Fatal("replaced an established stack identity")
	}
	// Updating manifest metadata must not erase the binding.
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "a", Source: "updated"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := s.PrepareStackKey(t.Context(), "a")
	if err != nil || !bytes.Equal(a.Seed, again.Seed) {
		t.Fatalf("key changed after reopening: %v", err)
	}
	id, err := s.GuestSSHIdentity(t.Context(), domain.Machine{Stack: "a"})
	if err != nil {
		t.Fatal(err)
	}
	public, err := a.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if id.PublicKey != public {
		t.Fatal("wrong stack identity")
	}
	info, err := os.Stat(id.PrivateKeyPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private key permissions: %v", err)
	}
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("Seed")) || bytes.Contains(data, []byte("seed")) {
		t.Fatal("key seed exposed in ordinary JSON")
	}
	if err := s.RemoveStackRegistration(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StackRegistration(t.Context(), "a"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("stack removal: %v", err)
	}
	if _, err := s.Key(t.Context(), b.ID); err != nil {
		t.Fatal("removing one stack affected another", err)
	}
}

func TestLegacyStackKeepsHostIdentity(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "legacy"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(t.Context(), domain.Machine{ID: "old", Name: "old", Stack: "legacy", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	key, err := s.PrepareStackKey(t.Context(), "legacy")
	if err != nil || key.ID != "" {
		t.Fatalf("legacy key silently rotated: %v", err)
	}
	old, err := s.GuestSSHIdentity(t.Context(), domain.Machine{Stack: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := s.GuestSSHIdentity(t.Context(), domain.Machine{})
	if err != nil || standalone.PrivateKeyPath != old.PrivateKeyPath {
		t.Fatalf("legacy fallback changed: %v", err)
	}
}

func TestStackKeyMigrationAndValidation(t *testing.T) {
	dir := t.TempDir()
	old, err := identity.Ensure(t.Context(), filepath.Join(dir, "ssh"))
	if err != nil {
		t.Fatal(err)
	}
	keyID, err := identity.ImportKey(old.PrivateKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	db := openStoreAtMigrationVersion(t, dir, 54)
	if _, err := db.Exec("INSERT INTO stack_registrations VALUES ('old','','','[]','2026-11-15T00:00:00Z','2026-11-15T00:00:00Z')"); err != nil {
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
	reg, err := s.StackRegistration(t.Context(), "old")
	if err != nil || reg.SSHKeyID != keyID.ID {
		t.Fatalf("migration: %v", err)
	}
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "bad", SSHKeyID: "missing"}); err == nil {
		t.Fatal("accepted dangling key reference")
	}
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "wrong"
	if err := s.PutKey(t.Context(), key); err == nil {
		t.Fatal("accepted mismatched key material")
	}
}

func TestStackSSHIdentityMaterializesTheStackKey(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := s.StackSSHIdentity(t.Context(), "missing"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("unregistered stack identity error = %v", err)
	}
	key, err := s.PrepareStackKey(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab", SSHKeyID: key.ID}); err != nil {
		t.Fatal(err)
	}
	id, err := s.StackSSHIdentity(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if id.PublicKey != public || id.PrivateKeyPath != filepath.Join(s.Dir(), "ssh", "keys", key.ID, "identity") {
		t.Fatalf("stack identity = %#v", id)
	}
	// The cache is regenerated from the database when it is missing.
	if err := os.RemoveAll(filepath.Dir(id.PrivateKeyPath)); err != nil {
		t.Fatal(err)
	}
	again, err := s.StackSSHIdentity(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(again.PrivateKeyPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("rematerialized key: %v", err)
	}
	// The guests of a stack registered without its own key use the default key.
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "legacy"}); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.StackSSHIdentity(t.Context(), "legacy")
	if err != nil {
		t.Fatal(err)
	}
	guest, err := s.GuestSSHIdentity(t.Context(), domain.Machine{Stack: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.PublicKey != guest.PublicKey || legacy.PublicKey == public {
		t.Fatalf("legacy stack identity = %#v, guests use %#v", legacy, guest)
	}
}

func TestStackSSHIdentityIgnoresKnownHosts(t *testing.T) {
	config := vmdconfig.Default()
	config.StrictHostKeyChecking = true
	s := MustNew(t.TempDir(), config)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	key, err := s.PrepareStackKey(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab", SSHKeyID: key.ID}); err != nil {
		t.Fatal(err)
	}
	// Strict host key checking is on and no managed known_hosts file exists.
	// Reporting the client key must neither require nor create it.
	id, err := s.StackSSHIdentity(t.Context(), "lab")
	if err != nil {
		t.Fatalf("StackSSHIdentity() with strict checking and no known_hosts: %v", err)
	}
	if id.KnownHostsPath != "" {
		t.Fatalf("KnownHostsPath = %q, want empty", id.KnownHostsPath)
	}
	if _, err := os.Lstat(filepath.Join(s.Dir(), "ssh", identity.KnownHostsFile)); !os.IsNotExist(err) {
		t.Fatalf("known_hosts was touched: %v", err)
	}
}
