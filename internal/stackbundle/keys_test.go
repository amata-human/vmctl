// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/state"
)

func keyedFixture(t *testing.T) (Service, string, *testRuntime, identity.Key) {
	t.Helper()
	s, path, runtime := fixture(t)
	source := s.Store
	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.PutKey(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	reg, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	reg.SSHKeyID = key.ID
	if err := s.Store.UpsertStackRegistration(t.Context(), reg); err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two", "three"} {
		if _, err := s.Store.Update(t.Context(), id, func(m *domain.Machine) error {
			m.Env = map[string]string{guestenv.SSHAuthorizedKeyEnvironment: strings.TrimSpace(strings.ReplaceAll(public, "vm-stack", "vm-managed"))}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s, path, runtime, key
}

func TestInsecureSnapshotRestoresStackIdentity(t *testing.T) {
	s, path, _, key := keyedFixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if b.Protection != nil || b.SSHKey == nil || b.SSHKey.ID != key.ID {
		t.Fatal("missing plaintext identity")
	}
	destination := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := destination.Close(); err != nil {
			t.Error(err)
		}
	})
	fixtureBase(t, destination)
	s.Store = destination
	resumed := 0
	s.RestoreMachine = func(ctx context.Context, _, _, _ string) error {
		restored, err := destination.GuestSSHIdentity(ctx, domain.Machine{Stack: "cluster"})
		if err != nil {
			return err
		}
		public, err := key.PublicKey()
		if err != nil {
			return err
		}
		if restored.PublicKey != public {
			t.Fatal("wrong restored identity")
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { resumed++; return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if resumed != 3 {
		t.Fatal("missing resumed machines")
	}
}

func TestProtectedSnapshotRestoresStackIdentityBeforeGuestResume(t *testing.T) {
	s, path, _, key := keyedFixture(t)
	if err := s.FreezeProtected(t.Context(), "cluster", path, "test-password"); err != nil {
		t.Fatal(err)
	}
	metadata, err := os.ReadFile(filepath.Join(path, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{key.ID, base64.StdEncoding.EncodeToString(key.Seed)} {
		if bytes.Contains(metadata, []byte(secret)) {
			t.Fatal("identity leaked into public metadata")
		}
	}
	destination := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := destination.Close(); err != nil {
			t.Error(err)
		}
	})
	fixtureBase(t, destination)
	s.Store = destination
	resumed := 0
	s.RestoreMachine = func(ctx context.Context, id, _, _ string) error {
		// Identity must be available even while execution is still being loaded.
		restored, err := destination.GuestSSHIdentity(ctx, domain.Machine{Stack: "cluster"})
		if err != nil {
			return err
		}
		public, err := key.PublicKey()
		if err != nil {
			return err
		}
		if restored.PublicKey != public {
			t.Fatal("destination selected the host key")
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { resumed++; return domain.Machine{}, nil }
	if err := s.RestoreProtected(t.Context(), path, "wrong"); err == nil {
		t.Fatal("accepted wrong password")
	}
	if resumed != 0 {
		t.Fatal("resumed before authentication")
	}
	if err := s.RestoreProtected(t.Context(), path, "test-password"); err != nil {
		t.Fatal(err)
	}
	if resumed != 3 {
		t.Fatal("missing resumed machines")
	}
	restored, err := destination.Key(t.Context(), key.ID)
	if err != nil || !bytes.Equal(restored.Seed, key.Seed) {
		t.Fatalf("lost stack key: %v", err)
	}
}

func TestSnapshotRejectsMissingOrMismatchedIdentity(t *testing.T) {
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	b := Bundle{Version: Version, Stack: domain.StackRegistration{SSHKeyID: key.ID}}
	if err := b.validateSSHKey(); err == nil {
		t.Fatal("accepted missing key")
	}
	b.SSHKey = &SnapshotKey{ID: key.ID, Seed: key.Seed}
	b.Machines = map[string]Machine{"one": {Spec: domain.Machine{Env: map[string]string{}}}}
	if err := b.validateSSHKey(); err == nil {
		t.Fatal("accepted unauthorized key")
	}
	b.Machines = nil
	b.SSHKey.ID = "wrong"
	if err := b.validateSSHKey(); err == nil {
		t.Fatal("accepted mismatched key ID")
	}
}

func TestPlaintextIdentityCannotBeRelayered(t *testing.T) {
	s, path, _, _ := keyedFixture(t)
	// Overlay conversion retains its existing protection requirement.
	if err := s.freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "relayered")
	if err := s.Relayer(t.Context(), path, output); err == nil || !strings.Contains(err.Error(), "require a protected snapshot") {
		t.Fatalf("plaintext relayer: %v", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("published private key without protection")
	}
}
