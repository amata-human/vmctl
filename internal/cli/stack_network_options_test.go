// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackNetworkOptionsPersistAndRequireRecreation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	path := filepath.Join(dir, "vm.yaml")
	enabled := []byte("version: \"0.4\"\nname: demo\nnetworks:\n  fabric:\n    options:\n      forward-lldp: true\n")
	if err := os.WriteFile(path, enabled, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	for apply := 0; apply < 2; apply++ {
		if code := c.Run(t.Context(), []string{"stack", "up", "-f", path}); code != 0 {
			t.Fatalf("stack up %d = %d: %s", apply, code, &stderr)
		}
	}
	network, err := c.Store.ResolveNetwork(t.Context(), "fabric")
	if err != nil {
		t.Fatal(err)
	}
	if !network.Options.ForwardLLDP || network.Stack != "demo" {
		t.Fatalf("saved stack network = %#v", network)
	}
	disabled := []byte("version: \"0.4\"\nname: demo\nnetworks:\n  fabric: {}\n")
	if err := os.WriteFile(path, disabled, 0o600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", path}); code == 0 {
		t.Fatal("stack up accepted a changed network option")
	}
	const want = "vm: stack network options changed\n  network: fabric\n  current forward-lldp: true\n  requested forward-lldp: false\n  hint: run 'vm stack down' before recreating it\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if code := c.Run(t.Context(), []string{"stack", "down", "-f", path}); code != 0 {
		t.Fatalf("stack down = %d: %s", code, &stderr)
	}
	if code := c.Run(t.Context(), []string{"stack", "up", "-f", path}); code != 0 {
		t.Fatalf("stack up after recreation = %d: %s", code, &stderr)
	}
	recreated, err := c.Store.ResolveNetwork(t.Context(), "fabric")
	if err != nil {
		t.Fatal(err)
	}
	if recreated.Options.ForwardLLDP || recreated.ID == network.ID {
		t.Fatalf("recreated stack network = %#v", recreated)
	}
}
