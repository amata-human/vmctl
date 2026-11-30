// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackFormatV6CreatesAndReconcilesZeroNICs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	path := filepath.Join(dir, "vm.yaml")
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	t.Cleanup(func() { closeTestStore(t, c.Store) })
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	b := &fakeVMBackend{}
	c.Backend, c.Network, c.Reconciler = b, nil, nil
	imagePath := filepath.Join(dir, "base.qcow2")
	if err := os.WriteFile(imagePath, []byte("test image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.AddImage(t.Context(), domain.Image{
		ID: "11111111-1111-4111-8111-111111111111", Tag: "base", DiskPath: imagePath,
		Format: "qcow2", Arch: "aarch64", CPUs: 1, MemoryMiB: 512,
	}); err != nil {
		t.Fatal(err)
	}
	config := "version: \"0.6\"\nname: lab\nvms:\n  node:\n    image: base\n    arch: aarch64\n    nics: []\n"
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if code := c.Run(t.Context(), []string{"stack", "up", "-f", path}); code != 0 {
			t.Fatalf("zero-NIC up %d: code %d: %s", attempt, code, &stderr)
		}
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if len(machine.NICs) != 0 || machine.AllowEgress || len(b.startedMachines) != 1 || len(b.startedMachines[0].NICs) != 0 {
		t.Fatalf("zero-NIC creation or idempotency failed: machine=%#v starts=%#v", machine, b.startedMachines)
	}
	if networks, err := c.Store.ListNetworks(t.Context()); err != nil || len(networks) != 0 {
		t.Fatalf("implicit networks = %#v, %v", networks, err)
	}
	for _, field := range []string{"nics: [{network: isolated}]", "nics: []"} {
		updated := strings.Replace(config, "nics: []", field, 1)
		updated = strings.Replace(updated, "vms:\n", "networks:\n  isolated: {}\nvms:\n", 1)
		if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}
		if code := c.Run(t.Context(), []string{"stack", "up", "--force", "-f", path}); code != 0 {
			t.Fatalf("reconcile %s: code %d: %s", field, code, &stderr)
		}
	}
	updated, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != machine.ID || len(updated.NICs) != 0 || len(b.startedMachines[len(b.startedMachines)-1].NICs) != 0 {
		t.Fatalf("removing the last NIC did not preserve a zero-NIC machine: %#v", updated)
	}
}
