// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"strconv"
	"testing"
)

func TestDeviceNetworkBindingSurvivesReload(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	d := teardownDevice(t, s)
	m := domain.Machine{ID: "machine", Name: "machine", Stack: "lab", State: domain.MachineStopped,
		Devices: []domain.DeviceAttachment{{Name: "nic", DeviceID: d.ID, Source: d.Name, Port: "left", Library: d.Library}},
		NICs:    []domain.MachineNIC{{NetworkID: "fabric-id", NetworkName: "fabric", NativeDevice: "nic"}}}
	if err := s.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := s.Resolve(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.NICs) != 1 || got.NICs[0].NativeDevice != "nic" {
		t.Fatalf("binding lost: %+v", got.NICs)
	}
}
func TestNativeDeviceNetworkRequiresExistingBinding(t *testing.T) {
	m := domain.Machine{Name: "dpu", NICs: []domain.MachineNIC{{NetworkID: "fabric", NativeDevice: "missing"}}}
	err := checkMachineConflicts(m, nil, "")
	if err == nil || err.Error() != "native device network binding is invalid\n  machine: dpu\n  attachment: missing" {
		t.Fatalf("error=%v", err)
	}
}

func TestDeviceNetworkMigrationPreservesOrdinaryNIC(t *testing.T) {
	for _, version := range []int64{46, 47} {
		t.Run(strconv.FormatInt(version, 10), func(t *testing.T) { testDeviceNetworkMigration(t, version) })
	}
}

func testDeviceNetworkMigration(t *testing.T, version int64) {
	t.Helper()
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, version)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machines (`+legacyMachineColumnsV48+`) VALUES (
 ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"host", "host", "", nil, "", "", "x86_64", "", "", "", "", "", "", "", 2, 512, 0, 0, 0, 42, "vm", "stopped", "2026-09-21T00:00:00Z", "", "", 8); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_nics
 (machine_id,ordinal,network_id,network_name,mac,ip,attachment_id,slot)
 VALUES ('host',0,'fabric','fabric','02:00:00:00:00:01','','fabric',0)`); err != nil {
		t.Fatal(err)
	}
	if version == 47 {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_hugetlb(machine_id) VALUES ('host')`); err != nil {
			t.Fatal(err)
		}
	}
	closeTestResource(t, db)
	s := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, s) })
	got, err := s.Resolve(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	if got.HugetlbBacked != (version == 47) {
		t.Fatal("migration changed existing HugeTLB setting")
	}
	if len(got.NICs) != 1 || got.NICs[0].NativeDevice != "" || got.NICs[0].MAC != "02:00:00:00:00:01" || got.NICs[0].Slot != 0 {
		t.Fatalf("migration changed ordinary NIC: %+v", got.NICs)
	}
}
