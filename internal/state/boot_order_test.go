// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDefaultBootOrderAndReservationSurviveReopen(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	order := []string{domain.BootNetwork, domain.BootDisk}
	machine := domain.Machine{ID: "host", Name: "host", State: domain.MachineStopped, BootOrder: order,
		BootSetting: &domain.BootSetting{ID: "bmc", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}}
	intent := bootselection.Reserve(machine, "accepted")
	intent.Accelerator = acceleration.Auto
	machine.BootIntent = &intent
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	saved, err := store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.BootOrder, order) || !reflect.DeepEqual(saved.BootIntent, &intent) {
		t.Fatalf("saved=%+v", saved)
	}
	if _, err := store.Update(t.Context(), "host", func(m *domain.Machine) error { return bootselection.Complete(m, "accepted") }); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if next := bootselection.Reserve(saved, "next"); next.Option.Source != domain.BootNetwork {
		t.Fatalf("next=%+v", next)
	}
	if _, err := store.Update(t.Context(), "host", func(m *domain.Machine) error { m.BootOrder = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootOrder != nil {
		t.Fatalf("cleared order=%v", saved.BootOrder)
	}
}

func TestBootOrderMigrationPreservesExistingPolicy(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 65)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machines (id,name,image,backing_image_id,backing_image_hash,disk_path,arch,
 machine_type,cpu_model,smbios_manufacturer,smbios_product,smbios_serial,nic_model,
 firmware,cpus,memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,
 created_at,stack,config_drive_path) VALUES (
 ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"host", "host", "", nil, "", "", "aarch64", "", "", "", "", "", "", "/firmware/edk2.fd", 2, 512, 0, 0, 42, "vm", "stopped", "2026-11-04T00:00:00Z", "", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_boot_settings (machine_id,selection_id,lifetime,option_json) VALUES ('host','bmc','once','{"source":"network"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_boot_intents (machine_id,intent_id,selection_id,lifetime,option_json,force,accelerator) VALUES ('host','accepted','bmc','once','{"source":"network"}',0,'auto')`); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	saved, err := store.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootOrder != nil || saved.BootSetting == nil || saved.BootIntent == nil || saved.BootIntent.DefaultBootOrder != nil || saved.BootIntent.Option.Source != domain.BootNetwork {
		t.Fatalf("migration changed existing boot policy: %+v", saved)
	}
	if err := bootselection.Complete(&saved, "accepted"); err != nil {
		t.Fatal(err)
	}
	if next := bootselection.Reserve(saved, "next"); next.Option.Source != domain.BootDisk {
		t.Fatalf("legacy default=%+v", next)
	}
}

func TestBootOrderUpgradePreservesBoardAndMemoryMerge(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 67)
	insertPreBoardMachine(t, db, domain.Machine{ID: "host", Name: "host", State: domain.MachineStopped})
	execMediaSQL(t, db, `UPDATE machines SET board_type = ? WHERE id = 'host'`, domain.BlueFieldBMCBoard)
	execMediaSQL(t, db, `INSERT INTO machine_memory_merge_disabled (machine_id) VALUES ('host')`)
	closeTestResource(t, db)
	store := MustNew(dir)
	machine, err := store.MachineByID(t.Context(), "host")
	if err != nil {
		closeTestResource(t, store)
		t.Fatal(err)
	}
	if machine.BoardType != domain.BlueFieldBMCBoard || !machine.MemoryMergeDisabled || len(machine.BootOrder) != 0 {
		closeTestResource(t, store)
		t.Fatalf("upgraded machine lost existing settings: %+v", machine)
	}
	order := []string{domain.BootNetwork, domain.BootDisk}
	_, err = store.Update(t.Context(), "host", func(m *domain.Machine) error { m.BootOrder = order; return nil })
	closeTestResource(t, store)
	if err != nil {
		t.Fatal(err)
	}
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	machine, err = store.MachineByID(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BoardType != domain.BlueFieldBMCBoard || !machine.MemoryMergeDisabled || !reflect.DeepEqual(machine.BootOrder, order) {
		t.Fatalf("boot-order write lost merged settings: %+v", machine)
	}
}
