// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"reflect"
	"testing"
)

func TestHardwareLayoutSurvivesRuntimeRemovalAndStoreReopen(t *testing.T) {
	directory := t.TempDir()
	store := MustNew(directory)
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "root-disk"}, {ID: "nic:admin"}, {ID: "nic:data"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{ID: "node-id", Name: "node", State: domain.MachineStopped, Runtime: &domain.Runtime{Generation: "prepared", Phase: domain.RuntimePrepared, Hardware: layout}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), machine.ID, func(m *domain.Machine) error { m.Runtime = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := MustNew(directory)
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	saved, err := reopened.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Runtime != nil || !reflect.DeepEqual(saved.Hardware, layout) {
		t.Fatalf("saved hardware=%+v", saved.Hardware)
	}
	next, err := pciplan.Plan("node", []pciplan.Device{{ID: "nic:new"}, {ID: "nic:data"}, {ID: "root-disk"}}, saved.Hardware)
	if err != nil {
		t.Fatal(err)
	}
	data, err := next.Lookup("nic:data")
	if err != nil {
		t.Fatal(err)
	}
	original, err := layout.Lookup("nic:data")
	if err != nil {
		t.Fatal(err)
	}
	if data != original {
		t.Fatal("surviving NIC moved after reopening the state")
	}
	added, err := next.Lookup("nic:new")
	if err != nil {
		t.Fatal(err)
	}
	freed, err := layout.Lookup("nic:admin")
	if err != nil {
		t.Fatal(err)
	}
	if added.Address != freed.Address {
		t.Fatal("new NIC did not reuse the first free position")
	}
}

func TestHardwareUpdateRejectsVolumeThatIsNoLongerReady(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddVolume(t.Context(), domain.Volume{ID: "data-id", Name: "data", Type: domain.VolumeTypeData, Phase: domain.VolumeDeleting, Path: "/data.raw", SizeBytes: 4096}); err != nil {
		t.Fatal(err)
	}
	_, err := store.Update(t.Context(), "node-id", func(machine *domain.Machine) error {
		machine.Volumes = []domain.VolumeAttachment{{VolumeID: "data-id"}}
		return nil
	})
	want := "machine volume is not ready\n  machine: node\n  volume: data\n  volume state: deleting\n  hint: finish the volume operation before creating the machine"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v; want %s", err, want)
	}
	saved, err := store.Resolve(t.Context(), "node-id")
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Volumes) != 0 {
		t.Fatal("failed hardware update changed saved attachments")
	}
}

func TestHardwareMigrationPreservesExistingTPMAndNICs(t *testing.T) {
	directory := t.TempDir()
	database := openStoreAtMigrationVersion(t, directory, 54)
	for _, statement := range []string{
		`INSERT INTO machines (id,name,image,disk_path,arch,machine_type,cpu_model,nic_model,firmware,cpus,memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,stack,max_nic_slots)
VALUES ('node','node','','','x86_64','','','','',2,512,0,0,42,'vm','stopped','2026-11-13T00:00:00Z','lab',8)`,
		`INSERT INTO machine_tpm(machine_id) VALUES ('node')`,
		`INSERT INTO machine_nics(machine_id,ordinal,network_id,network_name,mac,ip,attachment_id,slot,native_device)
VALUES ('node',0,'network','shared','02:00:00:00:00:05','','saved-nic',5,'')`,
	} {
		if _, err := database.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	closeTestResource(t, database)
	store := MustNew(directory)
	t.Cleanup(func() { closeTestResource(t, store) })
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if !machine.TPM || machine.CPUs != 2 || machine.Hardware != nil {
		t.Fatalf("migration changed existing machine settings: %+v", machine)
	}
	want := []domain.MachineNIC{{AttachmentID: "saved-nic", Slot: 5, NetworkID: "network", NetworkName: "shared", MAC: "02:00:00:00:00:05"}}
	if !reflect.DeepEqual(machine.NICs, want) {
		t.Fatalf("migration changed saved NIC identity or placement: %+v", machine.NICs)
	}
}
