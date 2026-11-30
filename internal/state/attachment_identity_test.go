// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

func TestNamedAttachmentIdentitySurvivesStoreReopenAndUpdate(t *testing.T) {
	directory := t.TempDir()
	s := MustNew(directory)
	d := teardownDevice(t, s)
	for _, name := range []string{"a", "m", "z"} {
		if err := s.AddVolume(t.Context(), domain.Volume{ID: name, Name: "lab/" + name, Path: "/volumes/" + name, SizeBytes: 4096, Phase: domain.VolumeReady, Stack: "lab"}); err != nil {
			t.Fatal(err)
		}
	}
	two, five := 2, 5
	m := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", State: domain.MachineStopped,
		NICs: []domain.MachineNIC{
			{LinkDown: true, AttachmentName: "z", AttachmentID: "saved-z", Slot: 5, NetworkID: "shared", NetworkName: "shared", MAC: "02:00:00:00:00:05"},
			{AttachmentName: "m", AttachmentID: "saved-m", Slot: 2, NetworkID: "shared", NetworkName: "shared", MAC: "02:00:00:00:00:02"},
		},
		Volumes: []domain.VolumeAttachment{{AttachmentName: "z", AttachmentSlot: &five, VolumeID: "z"}, {AttachmentName: "m", AttachmentSlot: &two, VolumeID: "m"}},
		Devices: []domain.DeviceAttachment{{Name: "nic", DeviceID: d.ID, Source: d.Name, Port: "left", Library: d.Library}},
	}
	var err error
	m.Hardware, err = pciplan.Plan(m.Name, []pciplan.Device{{ID: "device:nic", Requested: "0000:05:00.0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = MustNew(directory)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	saved, err := s.Resolve(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.NICs, m.NICs) || saved.Volumes[0].AttachmentName != "z" || *saved.Volumes[0].AttachmentSlot != 5 || saved.Volumes[1].AttachmentName != "m" || *saved.Volumes[1].AttachmentSlot != 2 || !reflect.DeepEqual(saved.Hardware, m.Hardware) {
		t.Fatalf("identity lost on reopen: NICs=%+v volumes=%+v devices=%+v", saved.NICs, saved.Volumes, saved.Devices)
	}
	updated, err := s.Update(t.Context(), m.ID, func(current *domain.Machine) error {
		var err error
		current.NICs, err = domain.ReconcileNamedNICs(current.Name, []domain.MachineNIC{
			{AttachmentName: "a", NetworkID: "shared", NetworkName: "shared", MAC: "02:00:00:00:00:01"}, current.NICs[0],
		}, current.NICs)
		if err != nil {
			return err
		}
		current.Volumes, err = domain.ReconcileNamedVolumes(current.Name, []domain.VolumeAttachment{
			{AttachmentName: "a", VolumeID: "a"}, current.Volumes[0],
		}, current.Volumes)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.NICs[1].AttachmentID != "saved-z" || updated.NICs[1].Slot != 5 || *updated.Volumes[1].AttachmentSlot != 5 || domain.VolumeSerial(updated.Volumes[1].VolumeID) != domain.VolumeSerial("z") {
		t.Fatalf("update changed retained attachment: %+v", updated)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Resolve(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NICs[1].Slot != 5 || *loaded.Volumes[1].AttachmentSlot != 5 || !reflect.DeepEqual(loaded.Hardware, m.Hardware) {
		t.Fatalf("update did not persist placement: %+v", loaded)
	}
}

func TestAttachmentIdentityMigrationPreservesLegacyNICPlacement(t *testing.T) {
	directory := t.TempDir()
	db := openStoreAtMigrationVersion(t, directory, 62)
	for _, statement := range []string{
		`INSERT INTO machines (id,name,image,disk_path,arch,machine_type,cpu_model,nic_model,firmware,cpus,memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,stack)
VALUES ('node','node','','','x86_64','','','','',1,512,0,0,0,'vm','stopped','2026-09-21T00:00:00Z','lab')`,
		`INSERT INTO machine_nics(machine_id,ordinal,network_id,network_name,mac,ip,attachment_id,slot,native_device)
VALUES ('node',3,'network','shared','02:00:00:00:00:05','','saved-legacy',5,'')`,
		`UPDATE machines SET qemu_runtime = '{"build_id":"saved-build","version":"11.1.0","directory":"/runtime/saved"}' WHERE id = 'node'`,
		`INSERT INTO machine_runtimes(machine_id,generation,phase,pid_file,qmp_path,log_path,boot_id,guest_agent_path,serial_path,namespace_pid,volume_attachments,qemu_runtime)
VALUES ('node','saved-generation','running','/pid','/qmp','','','','',0,'{"volumes":[{"volume_id":"saved-media","media_slot":2}]}','{"build_id":"saved-build","version":"11.1.0","directory":"/runtime/saved"}')`,
	} {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	closeTestResource(t, db)
	s := MustNew(directory)
	t.Cleanup(func() { closeTestResource(t, s) })
	got, err := s.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.NICs) != 1 || got.NICs[0].LinkDown || got.NICs[0].AttachmentName != "" || got.NICs[0].AttachmentID != "saved-legacy" || got.NICs[0].Slot != 5 || got.NICs[0].MAC != "02:00:00:00:00:05" {
		t.Fatalf("legacy attachment changed: %+v", got.NICs)
	}
	expectedQEMU := &domain.QEMURuntime{BuildID: "saved-build", Version: "11.1.0", Directory: "/runtime/saved"}
	if !reflect.DeepEqual(got.QEMU, expectedQEMU) || got.Runtime == nil || !reflect.DeepEqual(got.Runtime.QEMU, expectedQEMU) {
		t.Fatalf("migration changed QEMU identity: machine=%+v runtime=%+v", got.QEMU, got.Runtime)
	}
	expectedVolumes := &domain.RuntimeVolumeAttachments{Volumes: []domain.VolumeAttachment{{VolumeID: "saved-media", MediaSlot: 2}}}
	if got.Runtime.Generation != "saved-generation" || !reflect.DeepEqual(got.Runtime.VolumeAttachments, expectedVolumes) {
		t.Fatalf("migration changed runtime launch evidence: %+v", got.Runtime)
	}
}
