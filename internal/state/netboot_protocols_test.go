// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestNetbootProtocolsPersistAndCanBeCleared(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	if err := store.Add(t.Context(), domain.Machine{ID: "dpu", Name: "dpu", State: domain.MachineStopped, NetbootProtocols: []string{domain.NetbootProtocolHTTP}}); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "dpu")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.NetbootProtocols, []string{domain.NetbootProtocolHTTP}) {
		t.Fatalf("netboot protocols = %v after reopen", m.NetbootProtocols)
	}
	if _, err := store.Update(t.Context(), m.ID, func(m *domain.Machine) error { m.NetbootProtocols = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	m, err = store.Resolve(t.Context(), "dpu")
	if err != nil {
		t.Fatal(err)
	}
	if m.NetbootProtocols != nil {
		t.Fatalf("netboot protocols = %v, want cleared", m.NetbootProtocols)
	}
}

func TestNetbootProtocolsMigrationLeavesExistingMachinesUnset(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 51)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machines (id,name,image,backing_image_id,backing_image_hash,disk_path,arch,
machine_type,cpu_model,smbios_manufacturer,smbios_product,smbios_serial,nic_model,
firmware,cpus,memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,
created_at,stack,config_drive_path,max_nic_slots) VALUES (
 ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"dpu", "dpu", "", nil, "", "", "aarch64", "", "", "", "", "", "", "/firmware/edk2.fd", 2, 512, 0, 0, 42, "vm", "stopped", "2026-11-04T00:00:00Z", "", "", 8); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	m, err := store.Resolve(t.Context(), "dpu")
	if err != nil {
		t.Fatal(err)
	}
	if m.NetbootProtocols != nil {
		t.Fatalf("migration set netboot protocols %v on an existing machine", m.NetbootProtocols)
	}
}
