// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

func TestDiskModelMigratesLegacyRegistrationAndPersistsUpdates(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 51)
	_, err := db.ExecContext(t.Context(), `INSERT INTO machines
(id,name,image,backing_image_hash,disk_path,arch,machine_type,cpu_model,
smbios_manufacturer,smbios_product,smbios_serial,nic_model,firmware,cpus,
memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,
stack,config_drive_path,max_nic_slots)
VALUES ('legacy','dpu','','','/managed/disk.qcow2','aarch64','','','','','','','',
4,8192,0,0,0,'vm','stopped','2026-11-04T00:00:00Z','','',8)`)
	if err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	legacy, err := store.Resolve(t.Context(), "dpu")
	if err != nil || legacy.PrimaryDisk.Controller != "" || domain.EffectiveDiskController(legacy.PrimaryDisk.Controller) != "virtio-blk-pci" {
		t.Fatalf("migrated legacy = %#v, %v", legacy, err)
	}
	if _, err := store.Update(t.Context(), "dpu", func(machine *domain.Machine) error {
		machine.PrimaryDisk.Controller = "nvme"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	reopened := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, reopened) })
	saved, err := reopened.Resolve(t.Context(), "dpu")
	if err != nil || saved.PrimaryDisk.Controller != "nvme" || saved.DiskPath != legacy.DiskPath || saved.ID != legacy.ID {
		t.Fatalf("saved model or disk identity changed = %#v, %v", saved, err)
	}
	for _, model := range []string{"", "virtio-blk-pci", "nvme"} {
		machine := domain.Machine{ID: "id-" + model, Name: "node-" + model, PrimaryDisk: domain.DiskAttachment{Controller: model}, CreatedAt: time.Now().UTC(), State: domain.MachineStopped}
		if err := reopened.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
		got, err := reopened.Resolve(t.Context(), machine.Name)
		if err != nil || got.PrimaryDisk.Controller != model {
			t.Fatalf("added model = %q, %v", got.PrimaryDisk.Controller, err)
		}
	}
	if err := reopened.Add(t.Context(), domain.Machine{ID: "bad", Name: "bad", PrimaryDisk: domain.DiskAttachment{Controller: "bad"}, CreatedAt: time.Now(), State: domain.MachineStopped}); err == nil {
		t.Fatal("database accepted invalid disk model")
	}
}

func TestDiskModelPreviewMigrationRepairsMediaSlots(t *testing.T) {
	for _, version := range []int{52, 53} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			dir := t.TempDir()
			db := openStoreAtMigrationVersion(t, dir, 51)
			for _, id := range []string{"bmc", "target"} {
				execMediaSQL(t, db, `INSERT INTO machines
(id,name,image,backing_image_hash,disk_path,arch,machine_type,cpu_model,
smbios_manufacturer,smbios_product,smbios_serial,nic_model,firmware,cpus,
memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,
stack,config_drive_path,max_nic_slots)
VALUES (?,?,'','','/managed/disk.qcow2','aarch64','','','','','','','',
4,8192,0,0,0,'vm','stopped','2026-11-04T00:00:00Z','','',8)`, id, id)
			}
			execMediaSQL(t, db, `INSERT INTO power_bindings VALUES ('bmc','target','2026-10-22T00:00:00Z','2026-10-22T00:00:00Z')`)
			for _, id := range []string{"data", "cd"} {
				execMediaSQL(t, db, `INSERT INTO volumes VALUES (?, ?, ?,4,'ready','','2026-10-22T00:00:00Z')`, id, id, filepath.Join(dir, "volumes", id, "disk.raw"))
			}
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			execMediaSQL(t, tx, `INSERT INTO bmc_media_volumes VALUES ('cd','target','bmc')`)
			execMediaSQL(t, tx, `INSERT INTO media_volumes VALUES ('cd',?,'target')`, strings.Repeat("b", 64))
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			execMediaSQL(t, db, `INSERT INTO machine_volume_attachments VALUES ('target','data',0,0)`)
			execMediaSQL(t, db, `INSERT INTO machine_volume_attachments VALUES ('target','cd',1,1)`)

			execMediaSQL(t, db, `ALTER TABLE machines ADD COLUMN disk_model TEXT NOT NULL DEFAULT '' CHECK (disk_model IN ('','virtio-blk-pci','nvme'))`)
			execMediaSQL(t, db, `UPDATE machines SET disk_model='nvme' WHERE id='target'`)
			execMediaSQL(t, db, `INSERT INTO goose_db_version(version_id,is_applied) VALUES (52,1)`)
			if version == 53 {
				fs, err := migrations()
				if err != nil {
					t.Fatal(err)
				}
				provider, err := stateMigrationProvider(db, fs)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := provider.UpTo(t.Context(), 53); err != nil {
					t.Fatal(err)
				}
			}
			closeTestResource(t, db)
			store := MustNew(dir)
			t.Cleanup(func() { closeTestResource(t, store) })
			target, err := store.Resolve(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			if target.PrimaryDisk.Controller != "nvme" || target.ID != "target" || target.DiskPath != "/managed/disk.qcow2" {
				t.Fatalf("lost root disk identity: %+v", target)
			}
			if len(target.Volumes) != 2 || target.Volumes[0].VolumeID != "data" || target.Volumes[1].VolumeID != "cd" || target.Volumes[1].MediaSlot != 0 || target.Volumes[0].Controller != "" || target.Volumes[1].Controller != "" {
				t.Fatalf("migrated volumes = %+v", target.Volumes)
			}
			db, err = store.database(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var oldColumn int
			if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM pragma_table_info('machines') WHERE name = 'disk_model'`).Scan(&oldColumn); err != nil {
				t.Fatal(err)
			}
			if oldColumn != 0 {
				t.Fatal("preview controller remains on machine row")
			}
			var dataSlot sql.NullInt64
			if err := db.QueryRowContext(t.Context(), `SELECT media_slot FROM machine_volume_attachments WHERE volume_id = 'data'`).Scan(&dataSlot); err != nil || dataSlot.Valid {
				t.Fatalf("data volume slot = %+v %v, want NULL", dataSlot, err)
			}
			if backups := migrationBackups(t, dir, version, latestSchemaVersion); len(backups) != 1 {
				t.Fatalf("migration backups=%v", backups)
			}

		})
	}
}

func TestDiskModelMigrationRejectsInvalidPreview(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 55)
	execMediaSQL(t, db, `ALTER TABLE machines ADD COLUMN disk_model TEXT`)
	execMediaSQL(t, db, `INSERT INTO machines
(id,name,image,backing_image_hash,disk_path,arch,machine_type,cpu_model,
smbios_manufacturer,smbios_product,smbios_serial,nic_model,firmware,cpus,
memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,
stack,config_drive_path,disk_model)
VALUES ('bad','bad','','','','aarch64','','','','','','','',
4,8192,0,0,0,'vm','stopped','2026-11-04T00:00:00Z','','','unknown')`)
	fs, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := stateMigrationProvider(db, fs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 59); err == nil || !strings.Contains(err.Error(), "unsupported values") {
		t.Fatalf("migration error = %v", err)
	}
	var version int
	if err := db.QueryRowContext(t.Context(), `SELECT max(version_id) FROM goose_db_version WHERE is_applied=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 58 {
		t.Fatalf("failed migration advanced version to %d", version)
	}
	closeTestResource(t, db)
}

func TestDiskModelMigrationPreservesTPMAndHardware(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 55)
	execMediaSQL(t, db, `INSERT INTO machines
(id,name,image,backing_image_hash,disk_path,arch,machine_type,cpu_model,
smbios_manufacturer,smbios_product,smbios_serial,nic_model,firmware,cpus,
memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,
stack,config_drive_path)
VALUES ('node','node','','','/managed/disk.qcow2','aarch64','','','','','','','',
4,8192,0,0,0,'vm','stopped','2026-11-04T00:00:00Z','','')`)
	execMediaSQL(t, db, `INSERT INTO machine_tpm (machine_id) VALUES ('node')`)
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "root-disk"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveMachineHardware(t.Context(), db, domain.Machine{ID: "node", Hardware: layout}); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.PrimaryDisk.Controller != "" || !machine.TPM || !reflect.DeepEqual(machine.Hardware, layout) || machine.DiskPath != "/managed/disk.qcow2" {
		t.Fatalf("migration changed machine identity or hardware: %+v", machine)
	}
	if _, err := store.Update(t.Context(), "node", func(machine *domain.Machine) error {
		machine.PrimaryDisk.Controller = "nvme"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	machine, err = store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.PrimaryDisk.Controller != "nvme" || !machine.TPM || !reflect.DeepEqual(machine.Hardware, layout) {
		t.Fatalf("disk model update changed TPM or hardware: %+v", machine)
	}
	if backups := migrationBackups(t, dir, 55, latestSchemaVersion); len(backups) != 1 {
		t.Fatalf("migration backups = %v", backups)
	}
}

func TestVolumeAttachmentControllerRejectedBeforeRegistration(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	machine := domain.Machine{ID: "node", Name: "node", State: domain.MachineStopped,
		Volumes: []domain.VolumeAttachment{{VolumeID: "data", Controller: "bad"}},
	}
	want := "disk attachment controller is not supported\n  machine: node\n  attachment: data\n  received controller: bad\n  supported controllers: virtio-blk-pci, nvme"
	for _, operation := range []func() error{
		func() error { return store.ValidateMachineRegistration(t.Context(), machine) },
		func() error { return store.Add(t.Context(), machine) },
	} {
		err := operation()
		if err == nil || err.Error() != want {
			t.Fatalf("error=%v, want %q", err, want)
		}
	}
}
