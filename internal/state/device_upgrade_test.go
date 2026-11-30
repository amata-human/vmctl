// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDeviceMigrationsPreserveMainState(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 40)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO networks (id,name,bridge,mtu,created_at,stack,forward_lldp)
VALUES ('fabric','fabric','vmbfabric',9000,'2026-09-17T00:00:00Z','lab',1)`); err != nil {
		t.Fatal(err)
	}
	hash := "sha256:" + strings.Repeat("a", 64)
	digest := "sha256-nz64k-v1:" + strings.Repeat("b", 64)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO image_artifacts
(hash,disk_path,format,arch,cpu_model,cpus,memory_mib,boot_once_network,ssh_user,size_bytes,content_digest,managed,identity_version,virtual_size_bytes)
VALUES (?,'/images/base.raw','raw','x86_64','',2,1024,0,'vm',4096,?,1,5,4096)`, hash, digest); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	network, err := store.ResolveNetwork(t.Context(), "fabric")
	if err != nil {
		t.Fatal(err)
	}
	if !network.Options.ForwardLLDP || network.MTU != 9000 || network.Stack != "lab" {
		t.Fatalf("device migrations changed existing network: %#v", network)
	}
	images, err := store.ListImageArtifacts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[0].IdentityVersion != 5 || images[0].Hash != hash || images[0].ContentDigest != digest {
		t.Fatalf("device migrations changed existing image: %#v", images)
	}
	d := domain.VirtualDevice{ID: "device", Name: "lab/simple", Stack: "lab", Image: "nvcr.io/acme/simple:1.0.0", ImageDigest: "sha256:" + strings.Repeat("c", 64), Library: "/cache/device.so", Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "simple"}}
	if err := store.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	closeTestResource(t, store)
	store = MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	devices, err := store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].Phase != "ready" || devices[0].Image != d.Image || devices[0].ImageDigest != d.ImageDigest {
		t.Fatalf("device migrations did not persist image identity: %#v", devices)
	}
	if backups := migrationBackups(t, dir, 40, latestSchemaVersion); len(backups) != 1 {
		t.Fatalf("migration rollback points = %v", backups)
	}
}
