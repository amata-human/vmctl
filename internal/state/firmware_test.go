// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestFirmwarePinSurvivesReopenAndCanBeCleared(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	m := domain.Machine{ID: "host", Name: "host", State: domain.MachineStopped, Firmware: "/cache/firmware.bin", FirmwareImage: "registry.example.com/team/uefi:1.0.0", FirmwareDigest: "sha256:" + strings.Repeat("a", 64)}
	if err := store.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	got, err := store.Resolve(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Firmware != m.Firmware || got.FirmwareImage != m.FirmwareImage || got.FirmwareDigest != m.FirmwareDigest {
		t.Fatalf("firmware changed: %+v", got)
	}
	if _, err := store.Update(t.Context(), m.ID, func(m *domain.Machine) error { m.FirmwareImage = ""; m.FirmwareDigest = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err = store.Resolve(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirmwareImage != "" || got.FirmwareDigest != "" {
		t.Fatal("pin not cleared")
	}
}
func TestFirmwareMigrationPreservesExistingPath(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 45)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machines (`+legacyMachineColumnsV48+`) VALUES (
 ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"host", "host", "", nil, "", "", "x86_64", "", "", "", "", "", "", "/firmware/OVMF.fd", 2, 512, 0, 0, 0, 42, "vm", "stopped", "2026-09-21T00:00:00Z", "", "", 8); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if m.Firmware != "/firmware/OVMF.fd" || m.FirmwareImage != "" || m.FirmwareDigest != "" {
		t.Fatalf("migration changed firmware: %+v", m)
	}
	if backups := migrationBackups(t, dir, 45, latestSchemaVersion); len(backups) != 1 {
		t.Fatalf("backups=%v", backups)
	}
}
