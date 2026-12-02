// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"reflect"
	"testing"
)

func TestRuntimeVolumeAttachmentsSurviveReopen(t *testing.T) {
	for _, record := range []*domain.RuntimeVolumeAttachments{nil, {}, {Volumes: []domain.VolumeAttachment{{VolumeID: "second", MediaSlot: 1, Path: "/media", ReadOnly: true, OwnerBMCID: "bmc", OwnerTargetID: "node"}, {VolumeID: "first", MediaSlot: 0}}}} {
		dir := t.TempDir()
		store := MustNew(dir)
		if err := store.Add(t.Context(), domain.Machine{ID: "node", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{VolumeAttachments: record}}); err != nil {
			t.Fatal(err)
		}
		closeTestResource(t, store)
		store = MustNew(dir)
		got, err := store.Resolve(t.Context(), "node")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Runtime.VolumeAttachments, record) {
			t.Fatalf("record=%+v want=%+v", got.Runtime.VolumeAttachments, record)
		}
		closeTestResource(t, store)
	}
}

func TestRuntimeVolumeMigrationDoesNotInventLaunchEvidence(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 60)
	insertPreBoardMachine(t, db, domain.Machine{ID: "node", Name: "node", MachineType: domain.BlueFieldBMCMachine, State: domain.MachineRunning})
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_runtimes(machine_id,generation,phase,pid_file,qmp_path,log_path,boot_id,guest_agent_path,serial_path,namespace_pid) VALUES ('node','generation','running','/pid','/qmp','','','','',0)`); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	defer closeTestResource(t, store)
	got, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if got.BoardType != "" || got.MachineType != domain.BlueFieldBMCMachine {
		t.Fatal("upgrade changed the board selection")
	}
	if got.Runtime == nil || got.Runtime.VolumeAttachments != nil || got.Runtime.Generation != "generation" {
		t.Fatalf("migrated runtime=%+v", got.Runtime)
	}
}
