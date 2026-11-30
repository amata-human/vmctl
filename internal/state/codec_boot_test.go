// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"reflect"
	"strings"
	"testing"
)

func TestBootReservationSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	media := domain.BootOption{Source: domain.BootMedia, Media: &domain.MediaBootSelection{MediaID: "media", BMCID: "bmc", SHA256: strings.Repeat("a", 64)}}
	machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
		BootSetting: &domain.BootSetting{ID: "next", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}},
		BootIntent:  &domain.BootIntent{ID: "accepted", RestoreExecution: "/saved/execution.bin", LeavePaused: true, SettingID: "previous", Lifetime: domain.BootOnce, Option: media, Accelerator: "auto"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = MustNew(dir)
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.BootSetting, machine.BootSetting) || !reflect.DeepEqual(saved.BootIntent, machine.BootIntent) {
		t.Fatalf("round trip = %#v", saved)
	}
}

func TestBootMigrationPreservesPendingAndReservedOrdering(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 48)
	// This fixture deliberately names the legacy columns independently of the current codec.
	_, err := db.ExecContext(t.Context(), `INSERT INTO machines (id,name,image,disk_path,arch,machine_type,cpu_model,nic_model,firmware,cpus,memory_mib,allow_egress,boot_once_network,pending_boot_once_network,vsock_cid,ssh_user,state,created_at,stack) VALUES ('target','target','','','x86_64','','','','',2,1024,0,0,1,0,'','stopped','2026-10-06T00:00:00Z','')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_restarts(machine_id,force,accelerator,boot_once_network) VALUES ('target',1,'kvm',0)`); err != nil {
		t.Fatal(err)
	}
	selection := `{"media_id":"media","bmc_id":"bmc","sha256":"` + strings.Repeat("a", 64) + `"}`
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_media_boot(machine_id,restart_json) VALUES ('target',?)`, selection); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	machine, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootSetting == nil || machine.BootSetting.Option.Source != domain.BootNetwork {
		t.Fatalf("lost following boot: %#v", machine.BootSetting)
	}
	if machine.BootIntent == nil || machine.BootIntent.Option.Source != domain.BootMedia || machine.BootIntent.Option.Media.MediaID != "media" || !machine.BootIntent.Force {
		t.Fatalf("lost reservation: %#v", machine.BootIntent)
	}
	if machine.BootSetting.ID == machine.BootIntent.SettingID {
		t.Fatal("migration conflated independent selections")
	}
}

func TestMigrationRecoversUncertainMediaWithoutRestartAndKeepsFollowingSelection(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 48)
	for _, id := range []string{"uncertain", "stopped", "ambiguous"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO machines (id,name,image,disk_path,arch,machine_type,cpu_model,nic_model,firmware,cpus,memory_mib,allow_egress,boot_once_network,pending_boot_once_network,vsock_cid,ssh_user,state,created_at,stack) VALUES (?,?,'','','x86_64','','','','',2,1024,0,0,1,0,'','stopped','2026-10-06T00:00:00Z','')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"uncertain", "ambiguous"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_runtimes(machine_id,generation,phase,pid_file,qmp_path,log_path,boot_id,guest_agent_path,serial_path,namespace_pid) VALUES (?,'generation','launching','/pid','/qmp','','','','',0)`, id); err != nil {
			t.Fatal(err)
		}
	}
	attempt := `{"state":"uncertain","generation":"generation","selection":{"media_id":"media","bmc_id":"bmc","sha256":"` + strings.Repeat("a", 64) + `"}}`
	if _, err := db.ExecContext(t.Context(), `INSERT INTO machine_media_boot(machine_id,attempt_json) VALUES ('uncertain',?)`, attempt); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	recovered, err := store.Resolve(t.Context(), "uncertain")
	if err != nil {
		t.Fatal(err)
	}
	if recovered.BootIntent == nil || recovered.BootIntent.Option.Source != domain.BootMedia || recovered.BootIntent.Obstruction != "" {
		t.Fatalf("lost execution evidence: %#v", recovered.BootIntent)
	}
	if recovered.BootSetting == nil || recovered.BootSetting.ID == recovered.BootIntent.SettingID || recovered.BootSetting.Option.Source != domain.BootNetwork {
		t.Fatal("following selection conflated with legacy reservation")
	}
	stopped, err := store.Resolve(t.Context(), "stopped")
	if err != nil {
		t.Fatal(err)
	}
	if stopped.BootIntent != nil {
		t.Fatal("ordinary stopped machine acquired boot intent")
	}
	ambiguous, err := store.Resolve(t.Context(), "ambiguous")
	if err != nil {
		t.Fatal(err)
	}
	if ambiguous.BootIntent == nil || ambiguous.BootIntent.Obstruction != "legacy interrupted launch has no reserved boot source" {
		t.Fatalf("ambiguous source silently inferred: %#v", ambiguous.BootIntent)
	}
	count, err := readStore(t.Context(), store, func(r sqlRunner) (int, error) {
		var n int
		err := r.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('machine_restarts','machine_media_boot')`).Scan(&n)
		return n, err
	})
	if err != nil || count != 0 {
		t.Fatalf("obsolete boot tables retained: %d, %v", count, err)
	}
}
