// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identity"
)

func TestLegacyMigrationRecoversCatalogKeyWithoutFile(t *testing.T) {
	for _, version := range []int64{56, 57} {
		for _, brokenFile := range []bool{false, true} {
			if version == 56 && brokenFile {
				continue
			}
			dir := t.TempDir()
			key, err := identity.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			public, err := key.PublicKey()
			if err != nil {
				t.Fatal(err)
			}
			db := openStoreAtMigrationVersion(t, dir, version)
			if _, err := db.Exec("INSERT INTO keys(id,seed) VALUES(?,?)", key.ID, key.Seed); err != nil {
				t.Fatal(err)
			}
			stack := ""
			if version == 56 {
				stack = "legacy"
				if _, err := db.Exec("INSERT INTO stack_registrations VALUES ('legacy','','','[]','2026-11-15T00:00:00Z','2026-11-15T00:00:00Z',NULL)"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(`INSERT INTO machines (id,name,image,disk_path,arch,machine_type,cpu_model,nic_model,firmware,cpus,memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,stack) VALUES ('node','node','','','x86_64','','','','',2,1024,0,0,0,'','stopped','2026-10-06T00:00:00Z',?)`, stack); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO machine_environment VALUES('node',?,?)", guestenv.SSHAuthorizedKeyEnvironment, public); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if brokenFile {
				if err := os.MkdirAll(filepath.Join(dir, "ssh"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "ssh", "identity"), []byte("corrupt"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s := MustNew(dir)
			got, err := s.GuestSSHIdentity(t.Context(), domain.Machine{Stack: stack})
			if err != nil {
				t.Fatal(err)
			}
			if err := identity.SamePublicKey(got.PublicKey, public); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestLegacyDefaultMissingPrivateKeyDoesNotRotate(t *testing.T) {
	dir := t.TempDir()
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	db := openStoreAtMigrationVersion(t, dir, 57)
	if _, err := db.Exec(`INSERT INTO machines (id,name,image,disk_path,arch,machine_type,cpu_model,nic_model,firmware,cpus,memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,stack) VALUES ('node','node','','','x86_64','','','','',2,1024,0,0,0,'','stopped','2026-10-06T00:00:00Z','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO machine_environment VALUES('node',?,?)", guestenv.SSHAuthorizedKeyEnvironment, public); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := MustNew(dir)
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := s.DefaultKey(t.Context()); err == nil || !strings.Contains(err.Error(), "restore the original ssh/identity") {
		t.Fatalf("expected recovery guidance, got %v", err)
	}
}

func TestDatabaseOnlyRestoreRetainsDefaultAndStackKeys(t *testing.T) {
	source := t.TempDir()
	s := MustNew(source)
	defaultKey, err := s.DefaultKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stackKey, err := s.PrepareStackKey(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "cluster", SSHKeyID: stackKey.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Copy only a closed database: neither the legacy file nor SSH caches.
	data, err := os.ReadFile(filepath.Join(source, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	destination := t.TempDir()
	if err := os.WriteFile(filepath.Join(destination, databaseName), data, 0600); err != nil {
		t.Fatal(err)
	}
	restored := MustNew(destination)
	defer func() {
		if err := restored.Close(); err != nil {
			t.Error(err)
		}
	}()
	for stack, key := range map[string]identity.Key{"": defaultKey, "cluster": stackKey} {
		got, err := restored.GuestSSHIdentity(t.Context(), domain.Machine{Stack: stack})
		if err != nil {
			t.Fatal(err)
		}
		public, err := key.PublicKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := identity.SamePublicKey(got.PublicKey, public); err != nil {
			t.Fatal(err)
		}
	}
}
