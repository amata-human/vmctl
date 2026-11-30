// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortableKeyMaterializesForOpenSSH(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := KeyFromSeed(key.Seed)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID != key.ID {
		t.Fatal("key identity changed")
	}
	sshKeygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("OpenSSH unavailable")
	}
	for range 2 {
		id, err := restored.Materialize(t.Context(), t.TempDir(), false)
		if err != nil {
			t.Fatal(err)
		}
		public, err := exec.CommandContext(t.Context(), sshKeygen, "-y", "-f", id.PrivateKeyPath).Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(strings.Fields(string(public))[:2], " ") != strings.Join(strings.Fields(id.PublicKey)[:2], " ") {
			t.Fatal("private key does not authorize stack public key")
		}
	}
}

func TestPortableKeyHonorsHostTrustPolicy(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := key.Materialize(t.Context(), dir, true); err == nil {
		t.Fatal("ignored strict host trust")
	}
	known := filepath.Join(dir, "ssh", KnownHostsFile)
	if err := os.WriteFile(known, []byte("host key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := key.Materialize(t.Context(), dir, true)
	if err != nil || id.KnownHostsPath != known {
		t.Fatalf("host trust changed: %v", err)
	}
	if _, err := KeyFromSeed([]byte("short")); err == nil {
		t.Fatal("accepted invalid seed")
	}
	key.ID = "../../escape"
	if _, err := key.Materialize(t.Context(), dir, false); err == nil {
		t.Fatal("accepted invalid key ID")
	}
}
