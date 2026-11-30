// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"testing"
)

func TestHugeTLBPersistsAndCanBeDisabled(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	if err := store.Add(t.Context(), domain.Machine{ID: "node", Name: "node", State: domain.MachineStopped, HugetlbBacked: true}); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if !m.HugetlbBacked {
		t.Fatal("HugeTLB setting lost after reopen")
	}
	if _, err := store.Update(t.Context(), m.ID, func(m *domain.Machine) error { m.HugetlbBacked = false; return nil }); err != nil {
		t.Fatal(err)
	}
	m, err = store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if m.HugetlbBacked {
		t.Fatal("HugeTLB setting not cleared")
	}
}
func TestHugeTLBMigrationDefaultsToFalse(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 46)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machines (`+legacyMachineColumnsV48+`) VALUES (
 ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"host", "host", "", nil, "", "", "x86_64", "", "", "", "", "", "", "", 2, 512, 0, 0, 0, 42, "vm", "stopped", "2026-10-02T00:00:00Z", "", "", 8); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if m.HugetlbBacked {
		t.Fatal("migration enabled HugeTLB for an existing machine")
	}
}
