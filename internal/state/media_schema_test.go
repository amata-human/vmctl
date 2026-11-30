// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func execMediaSQL(t *testing.T, db sqlRunner, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func mediaSchemaFixture(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	for _, id := range []string{"bmc", "target", "other"} {
		if err := store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), "bmc", "target", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.AddDevice(t.Context(), domain.VirtualDevice{ID: "device", Name: "board", Descriptor: device.Descriptor{ABI: 2, Name: "board", Ports: map[string]device.PCIInterface{"chip": {Chip: true}}}, Ports: []domain.DevicePort{{Name: "chip", BindingID: "binding"}}}); err != nil {
		t.Fatal(err)
	}
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return store, db
}

func insertMediaSQL(t *testing.T, db sqlRunner, id, owner string) {
	t.Helper()
	execMediaSQL(t, db, `INSERT INTO volumes VALUES (?, ?, ?, 4, 'ready', '', '2026-10-22T00:00:00Z')`, id, id, "/volumes/"+id+"/disk.raw")
	switch owner {
	case "bmc":
		execMediaSQL(t, db, `INSERT INTO bmc_media_volumes VALUES (?, 'target', 'bmc')`, id)
	case "device":
		execMediaSQL(t, db, `INSERT INTO device_media_volumes VALUES (?, 'target', 'device', 'chip', 'binding', 'epoch')`, id)
	default:
		t.Fatalf("unknown test owner %q", owner)
	}
	execMediaSQL(t, db, `INSERT INTO media_volumes VALUES (?, ?, 'target')`, id, strings.Repeat("a", 64))
}

func TestMediaOwnerSubtypeConstraints(t *testing.T) {
	tests := []struct {
		name          string
		statements    []string
		commitFailure bool
	}{
		{"ownerless media", []string{`INSERT INTO media_volumes VALUES ('new', '` + strings.Repeat("a", 64) + `', 'target')`}, false},
		{"orphan BMC subtype", []string{`INSERT INTO bmc_media_volumes VALUES ('new','target','bmc')`}, true},
		{"orphan device subtype", []string{`INSERT INTO device_media_volumes VALUES ('new','target','device','chip','binding','epoch')`}, true},
		{"BMC then device", []string{`INSERT INTO bmc_media_volumes VALUES ('new','target','bmc')`, `INSERT INTO device_media_volumes VALUES ('new','target','device','chip','binding','epoch')`}, false},
		{"device then BMC", []string{`INSERT INTO device_media_volumes VALUES ('new','target','device','chip','binding','epoch')`, `INSERT INTO bmc_media_volumes VALUES ('new','target','bmc')`}, false},
		{"BMC pair mismatch", []string{`INSERT INTO bmc_media_volumes VALUES ('new','other','bmc')`}, false},
		{"missing device", []string{`INSERT INTO device_media_volumes VALUES ('new','target','missing','chip','binding','epoch')`}, false},
		{"BMC target mismatch", []string{`INSERT INTO bmc_media_volumes VALUES ('new','target','bmc')`, `INSERT INTO media_volumes VALUES ('new','` + strings.Repeat("a", 64) + `','other')`}, true},
		{"device target mismatch", []string{`INSERT INTO device_media_volumes VALUES ('new','target','device','chip','binding','epoch')`, `INSERT INTO media_volumes VALUES ('new','` + strings.Repeat("a", 64) + `','other')`}, true},
		{"missing target", []string{`INSERT INTO device_media_volumes VALUES ('new','missing','device','chip','binding','epoch')`, `INSERT INTO media_volumes VALUES ('new','` + strings.Repeat("a", 64) + `','missing')`}, false},
		{"empty epoch", []string{`INSERT INTO device_media_volumes VALUES ('new','target','device','chip','binding','')`}, false},
		{"empty port", []string{`INSERT INTO device_media_volumes VALUES ('new','target','device','','binding','epoch')`}, false},
		{"empty binding", []string{`INSERT INTO device_media_volumes VALUES ('new','target','device','chip','','epoch')`}, false},
		{"invalid content hash", []string{`INSERT INTO bmc_media_volumes VALUES ('new','target','bmc')`, `INSERT INTO media_volumes VALUES ('new','invalid','target')`}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, db := mediaSchemaFixture(t)
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
					t.Error(err)
				}
			})
			execMediaSQL(t, tx, `INSERT INTO volumes VALUES ('new','new','/new',4,'ready','','2026-10-22T00:00:00Z')`)
			for i, statement := range tc.statements {
				_, err = tx.ExecContext(t.Context(), statement)
				if err != nil {
					if tc.commitFailure || i != len(tc.statements)-1 {
						t.Fatalf("unexpected early rejection: %v", err)
					}
					return
				}
			}
			if !tc.commitFailure {
				t.Fatal("invalid ownership was accepted")
			}
			if err := tx.Commit(); err == nil {
				t.Fatal("orphan or mismatched owner committed")
			}
		})
	}
}

func TestMediaOwnerSubtypeDeletionAndExclusivity(t *testing.T) {
	_, db := mediaSchemaFixture(t)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	insertMediaSQL(t, tx, "bmc-image", "bmc")
	insertMediaSQL(t, tx, "device-image", "device")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DELETE FROM media_volumes WHERE volume_id='bmc-image'`,
		`DELETE FROM media_volumes WHERE volume_id='device-image'`,
		`DELETE FROM bmc_media_volumes`, `DELETE FROM device_media_volumes`,
		`UPDATE bmc_media_volumes SET bmc_machine_id='other'`,
		`UPDATE device_media_volumes SET device_epoch='other'`,
		`UPDATE media_volumes SET target_machine_id='other'`,
		`DELETE FROM power_bindings`, `DELETE FROM virtual_devices`, `DELETE FROM machines WHERE id='target'`,
		`INSERT INTO device_media_volumes VALUES ('another','target','device','chip','binding','epoch')`,
	} {
		if _, err := db.ExecContext(t.Context(), statement); err == nil {
			t.Fatalf("invalid mutation succeeded: %s", statement)
		}
	}
	execMediaSQL(t, db, `DELETE FROM volumes`)
	for _, table := range []string{"media_volumes", "bmc_media_volumes", "device_media_volumes"} {
		var count int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s retains %d rows after volume deletion", table, count)
		}
	}
	execMediaSQL(t, db, `DELETE FROM power_bindings`)
	execMediaSQL(t, db, `DELETE FROM virtual_devices`)
}

func TestMediaOwnerMigrationPreservesBMCAndData(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 50)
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
	hash := strings.Repeat("b", 64)
	execMediaSQL(t, db, `INSERT INTO media_volumes VALUES ('cd',?,'bmc','target')`, hash)
	execMediaSQL(t, db, `INSERT INTO machine_volume_attachments VALUES ('target','cd',0,1)`)
	selection := fmt.Sprintf(`{"source":"media","media":{"media_id":"cd","sha256":"%s","size_bytes":4,"bmc_id":"bmc"}}`, hash)
	execMediaSQL(t, db, `INSERT INTO machine_boot_settings VALUES ('target','selection','once',?)`, selection)
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	media, err := store.ResolveVolume(t.Context(), "cd")
	if err != nil {
		t.Fatal(err)
	}
	if media.OwnerBMCMachineID != "bmc" || media.OwnerTargetID != "target" || media.OwnerDevice != nil || media.ContentSHA256 != hash || media.AttachedMachineID != "target" {
		t.Fatalf("migrated media=%+v", media)
	}
	data, err := store.ResolveVolume(t.Context(), "data")
	if err != nil || data.Type != domain.VolumeTypeData {
		t.Fatalf("migrated data=%+v %v", data, err)
	}
	db, err = store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var saved string
	if err := db.QueryRowContext(t.Context(), `SELECT option_json FROM machine_boot_settings`).Scan(&saved); err != nil || saved != selection {
		t.Fatalf("boot setting changed: %q %v", saved, err)
	}
	if backups := migrationBackups(t, dir, 50, latestSchemaVersion); len(backups) != 1 {
		t.Fatalf("migration backups=%v", backups)
	}
	version, err := readStoredSchemaVersion(t.Context(), db)
	if err != nil || version != latestSchemaVersion {
		t.Fatalf("version=%d %v", version, err)
	}
	rows, err := db.QueryContext(t.Context(), `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Error("migrated database has foreign-key violations")
	}
	if err := rows.Err(); err != nil {
		t.Error(err)
	}
	closeTestResource(t, rows)
}

func TestMediaOwnerMigrationRejectsUnmergedFileBackedMedia(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 50)
	path := filepath.Join(dir, "volumes", "draft", "media", "disk.raw")
	execMediaSQL(t, db, `INSERT INTO volumes VALUES ('draft','draft',?,4,'ready','','2026-10-22T00:00:00Z')`, path)
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	_, err := store.ListVolumes(t.Context())
	backups := migrationBackups(t, dir, 50, latestSchemaVersion)
	if len(backups) != 1 {
		t.Fatalf("migration backup = %v", backups)
	}
	want := "state database migration failed\n  source: " + filepath.Join(dir, databaseName) + "\n  target version: " + strconv.Itoa(latestSchemaVersion) + "\n  migration backup: " + backups[0] + "\n  problem: unmerged file-backed media must be cleaned up before migration\n  volume: draft\n  storage path: " + path + "\n  hint: use the matching preview vm to remove its test stacks and media, then retry; the database has not been changed"
	if err == nil || err.Error() != want {
		t.Fatalf("migration error=%v, want %s", err, want)
	}
	db, err = openReadOnlyTestDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, db)
	version, err := readStoredSchemaVersion(t.Context(), db)
	if err != nil || version != 50 {
		t.Fatalf("failed migration changed schema: %d %v", version, err)
	}
	var saved string
	if err := db.QueryRowContext(t.Context(), `SELECT path FROM volumes WHERE id='draft'`).Scan(&saved); err != nil || saved != path {
		t.Fatalf("draft volume changed: %q %v", saved, err)
	}
}

// Before two inserted media a target held at most one, so migration 52 keeps an
// inserted medium at slot 0, the slot whose serial matches the former layout.
func TestMediaSlotMigrationKeepsInsertedMediaAtSlotZero(t *testing.T) {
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
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	target, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if len(target.Volumes) != 2 || target.Volumes[0].VolumeID != "data" || target.Volumes[1].VolumeID != "cd" || target.Volumes[1].MediaSlot != 0 {
		t.Fatalf("migrated volumes = %+v", target.Volumes)
	}
	db, err = store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var dataSlot sql.NullInt64
	if err := db.QueryRowContext(t.Context(), `SELECT media_slot FROM machine_volume_attachments WHERE volume_id = 'data'`).Scan(&dataSlot); err != nil || dataSlot.Valid {
		t.Fatalf("data volume slot = %+v %v, want NULL", dataSlot, err)
	}
	if backups := migrationBackups(t, dir, 51, latestSchemaVersion); len(backups) != 1 {
		t.Fatalf("migration backups=%v", backups)
	}
}
