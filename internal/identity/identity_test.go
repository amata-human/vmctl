// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identity

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestUint32LengthRejectsOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("int cannot represent a length larger than uint32 on this platform")
	}
	overflow := uint64(math.MaxUint32) + 1
	if _, err := uint32Length(int(overflow)); err == nil {
		t.Fatal("uint32Length accepted a value larger than uint32")
	}
}

func TestEnsureCreatesAndReusesIdentity(t *testing.T) {
	dir := t.TempDir()
	first, err := Ensure(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Ensure(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.PublicKey != second.PublicKey || !strings.HasPrefix(first.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("identity was not reused: %#v %#v", first, second)
	}
	info, err := os.Stat(first.PrivateKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %o", info.Mode().Perm())
	}
	if _, err := exec.LookPath("ssh-keygen"); err == nil {
		output, err := exec.Command("ssh-keygen", "-y", "-f", first.PrivateKeyPath).CombinedOutput()
		if err != nil {
			t.Fatalf("OpenSSH rejected managed identity: %v: %s", err, output)
		}
		if !strings.HasPrefix(string(output), "ssh-ed25519 ") {
			t.Fatalf("unexpected OpenSSH public key: %q", output)
		}
	}
}

func TestEnsureRejectsIncompleteIdentity(t *testing.T) {
	dir := t.TempDir()
	privatePath := dir + "/identity"
	if err := os.WriteFile(privatePath, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Ensure(t.Context(), dir)
	if err == nil || !strings.Contains(err.Error(), "managed SSH identity is incomplete") || !strings.Contains(err.Error(), "missing file: "+privatePath+".pub") {
		t.Fatalf("Ensure error = %v", err)
	}
}

func TestEnsureForGuestSSHIgnoresKnownHostsUnlessStrict(t *testing.T) {
	dir := t.TempDir()
	knownHosts := filepath.Join(dir, KnownHostsFile)
	if err := os.WriteFile(knownHosts, []byte("vm-* ssh-ed25519 AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loose, err := EnsureForGuestSSH(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if loose.KnownHostsPath != "" {
		t.Fatalf("KnownHostsPath without strict checking = %q, want empty even though the file exists", loose.KnownHostsPath)
	}
	plain, err := Ensure(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if plain.KnownHostsPath != "" {
		t.Fatalf("Ensure KnownHostsPath = %q, want empty", plain.KnownHostsPath)
	}
	strict, err := EnsureForGuestSSH(t.Context(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if strict.KnownHostsPath != knownHosts || strict.PrivateKeyPath != loose.PrivateKeyPath {
		t.Fatalf("strict identity = %#v, want known hosts %q and the same private key", strict, knownHosts)
	}
}

func TestEnsureForGuestSSHStrictRequiresKnownHosts(t *testing.T) {
	dir := t.TempDir()
	_, err := EnsureForGuestSSH(t.Context(), dir, true)
	knownHosts := filepath.Join(dir, KnownHostsFile)
	if err == nil || !strings.Contains(err.Error(), "strict host key checking requires managed SSH known hosts") || !strings.Contains(err.Error(), "expected path: "+knownHosts) {
		t.Fatalf("EnsureForGuestSSH error = %v", err)
	}
	if _, err := EnsureForGuestSSH(t.Context(), dir, false); err != nil {
		t.Fatalf("EnsureForGuestSSH without strict checking error = %v", err)
	}
}

func TestEnsureForGuestSSHStrictRejectsNonRegularKnownHosts(t *testing.T) {
	dir := t.TempDir()
	knownHosts := filepath.Join(dir, KnownHostsFile)
	if err := os.Symlink("/dev/null", knownHosts); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureForGuestSSH(t.Context(), dir, true)
	if err == nil || !strings.Contains(err.Error(), "managed SSH known hosts is not a regular file") || !strings.Contains(err.Error(), "expected path: "+knownHosts) {
		t.Fatalf("EnsureForGuestSSH error = %v", err)
	}
}
