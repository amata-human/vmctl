// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestMemoryMergeSettingPersistsAndCanBeCleared(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	if err := store.Add(t.Context(), domain.Machine{ID: "node", Name: "node", State: domain.MachineStopped, MemoryMergeDisabled: true}); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if !m.MemoryMergeDisabled {
		t.Fatal("memory merge setting lost after reopen")
	}
	if _, err := store.Update(t.Context(), m.ID, func(m *domain.Machine) error { m.MemoryMergeDisabled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	m, err = store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if m.MemoryMergeDisabled {
		t.Fatal("memory merge setting not cleared")
	}
}

func TestMemoryMergeMigrationKeepsMergingAllowed(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 65)
	if err := insertMachineRow(t.Context(), db, domain.Machine{ID: "host", Name: "host", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if m.MemoryMergeDisabled {
		t.Fatal("migration disabled memory merging for an existing machine")
	}
}
