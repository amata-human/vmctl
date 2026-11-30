// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
)

func TestPublishedImageUsesNonzeroDigestAndRetainsLegacyIdentity(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	payload := make([]byte, 3*contentdigest.BlockSize+13)
	copy(payload[contentdigest.BlockSize-3:], "cross-boundary")
	source := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(source, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{2, 3, 4, 0} {
		image, err := store.PublishImage(t.Context(), domain.Image{
			ID: fmt.Sprintf("image-%d", version), Tag: fmt.Sprintf("test/%d", version),
			DiskPath: source, Format: "raw", Arch: "x86_64", IdentityVersion: version, CreatedAt: time.Unix(1, 0).UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		wantVersion, algorithm := version, contentdigest.SHA256
		if version == 0 {
			wantVersion, algorithm = imageartifact.IdentityVersion, contentdigest.Nonzero
		}
		want, err := contentdigest.Bytes(algorithm, payload)
		if err != nil {
			t.Fatal(err)
		}
		if image.IdentityVersion != wantVersion || image.ContentDigest != want {
			t.Fatalf("publication = v%d %s; want v%d %s", image.IdentityVersion, image.ContentDigest, wantVersion, want)
		}
		if err := store.VerifyImage(image); err != nil {
			t.Fatal(err)
		}
		resolved, err := store.ResolveImage(t.Context(), image.Tag)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Hash != image.Hash || resolved.ContentDigest != image.ContentDigest {
			t.Fatal("stored identity changed")
		}
	}
}

func TestNonzeroMigrationPreservesExistingArtifactsAndReferences(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 39)
	digest := "sha256:" + strings.Repeat("b", 64)
	for version := 1; version <= 4; version++ {
		hash := fmt.Sprintf("sha256:%064d", version)
		var parent any
		if version == 4 {
			parent = fmt.Sprintf("sha256:%064d", 3)
		}
		if _, err := db.Exec(`INSERT INTO image_artifacts
(hash, disk_path, format, arch, cpu_model, cpus, memory_mib, boot_once_network, ssh_user, size_bytes, content_digest, managed, identity_version, parent_hash, virtual_size_bytes)
VALUES (?, ?, 'qcow2', 'x86_64', '', 2, 1024, 0, 'vm', 4, ?, 1, ?, ?, 4294967296)`,
			hash, filepath.Join(dir, "images", fmt.Sprint(version), "disk.qcow2"), digest, version, parent); err != nil {
			closeTestResource(t, db)
			t.Fatal(err)
		}
	}
	hash := fmt.Sprintf("sha256:%064d", 4)
	if _, err := db.Exec(`INSERT INTO image_versions
(id, name, version, hash, disk_path, format, arch, cpus, memory_mib, boot_once_network, ssh_user, size_bytes, content_digest, managed, created_at, artifact_hash)
VALUES ('old-image', 'legacy', 1, 'old-image', ?, 'qcow2', 'x86_64', 2, 1024, 0, 'vm', 4, ?, 1, '2026-08-14T00:00:00Z', ?)`, filepath.Join(dir, "images", "4", "disk.qcow2"), digest, hash); err != nil {
		closeTestResource(t, db)
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_tags VALUES ('legacy', 'old-image', '2026-08-14T00:00:00Z')`); err != nil {
		closeTestResource(t, db)
		t.Fatal(err)
	}
	closeTestResource(t, db)
	store := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, store) })
	artifacts, err := store.ListImageArtifacts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 4 {
		t.Fatalf("artifacts after migration = %d", len(artifacts))
	}
	for _, image := range artifacts {
		if image.ContentDigest != digest || image.Hash != fmt.Sprintf("sha256:%064d", image.IdentityVersion) || image.DiskPath != filepath.Join(dir, "images", fmt.Sprint(image.IdentityVersion), "disk.qcow2") {
			t.Fatalf("migration rewrote legacy artifact: %#v", image)
		}
	}
	image, err := store.ResolveImage(t.Context(), "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if image.Hash != hash || image.ID != "old-image" || image.IdentityVersion != 4 || image.ParentHash != fmt.Sprintf("sha256:%064d", 3) {
		t.Fatalf("migration changed image version/parent references: %#v", image)
	}
	if backups := migrationBackups(t, dir, 39, latestSchemaVersion); len(backups) != 1 {
		t.Fatalf("migration backup = %v", backups)
	}
	if _, err := store.RemoveImage(t.Context(), "legacy"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PruneImageArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
}
