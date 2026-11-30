// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestImportBundleRejectsChangedDiskContent(t *testing.T) {
	source := state.MustNew(t.TempDir())
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("original disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := source.PublishImage(t.Context(), domain.Image{
		ID: "source", Tag: "bundle/source", DiskPath: disk, Format: "raw",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := NewImageService(source, nil, nil).ResolveExportBundle(t.Context(), image.Tag)
	if err != nil {
		t.Fatal(err)
	}
	// Keep metadata and file length intact, but give publication different bytes.
	if err := os.WriteFile(disk, []byte("modified disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle.Image.DiskPath, bundle.Layers[0].DiskPath = disk, disk
	destination := state.MustNew(t.TempDir())
	importer := NewImageService(destination, nil, nil)
	importer.Disks = standaloneInspector{info: qemuimg.Info{Format: image.Format}}
	_, err = importer.ImportBundle(t.Context(), BundleImportRequest{
		Bundle: bundle, SourceLabel: "registry.example/team/image:v1", Tag: "bundle/imported",
		ExpectedHash: image.Hash, ExpectedArch: image.Arch,
	})
	if err == nil || !diagnostic.IsCode(err, diagnostic.CodeCorrupt) || !strings.Contains(err.Error(), "identity does not match") {
		t.Fatalf("ImportBundle() accepted changed bytes: %v", err)
	}
	images, err := destination.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 0 {
		t.Fatalf("corrupt bundle published images: %#v", images)
	}
}

func TestImportBundleRejectsEmptyChain(t *testing.T) {
	service := NewImageService(state.MustNew(t.TempDir()), nil, nil)
	_, err := service.ImportBundle(t.Context(), BundleImportRequest{SourceLabel: "registry.example/team/image:v1"})
	const want = "image artifact layer chain is invalid\n  source: registry.example/team/image:v1\n  hint: obtain a complete artifact exported by a compatible vm version"
	if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
		t.Fatalf("ImportBundle() error = %v, want %s", err, want)
	}
}
