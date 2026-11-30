// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type standaloneInspector struct {
	bundleLayerInspector
	info qemuimg.Info
	err  error
}

func (s standaloneInspector) Inspect(context.Context, string) (qemuimg.Info, error) {
	return s.info, s.err
}

func TestImportBundleInspectsSingleLayer(t *testing.T) {
	source := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(disk, []byte("hash-verified image bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	image, err := source.PublishImage(t.Context(), domain.Image{ID: "source", Tag: "source", DiskPath: disk, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 4096, CreatedAt: time.Unix(1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := NewImageService(source, nil, nil).ResolveExportBundle(t.Context(), image.Tag)
	if err != nil {
		t.Fatal(err)
	}
	inspectionFailure := errors.New("inspection failed")
	for _, tc := range []struct {
		name  string
		info  qemuimg.Info
		cause error
		want  string
	}{
		{name: "external backing", info: qemuimg.Info{Format: "qcow2", VirtualSizeBytes: 4096, BackingFilename: "/outside/host-file"}, want: "unexpectedly has backing file \"/outside/host-file\""},
		{name: "resolved external backing", info: qemuimg.Info{Format: "qcow2", VirtualSizeBytes: 4096, FullBackingFilename: "/outside/host-file"}, want: "unexpectedly has backing file \"/outside/host-file\""},
		{name: "format", info: qemuimg.Info{Format: "raw", VirtualSizeBytes: 4096}, want: "disk format"},
		{name: "virtual size", info: qemuimg.Info{Format: "qcow2", VirtualSizeBytes: 8192}, want: "virtual size"},
		{name: "inspection error", cause: inspectionFailure, want: "inspection failed"},
		{name: "valid", info: qemuimg.Info{Format: "qcow2", VirtualSizeBytes: 4096}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			destination := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := destination.Close(); err != nil {
					t.Error(err)
				}
			})
			service := NewImageService(destination, nil, nil)
			service.Disks = standaloneInspector{info: tc.info, err: tc.cause}
			_, err := service.ImportBundle(t.Context(), BundleImportRequest{Bundle: bundle, SourceLabel: "single.vmi", Tag: "imported"})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			const want = "image artifact layer chain is invalid\n  source: single.vmi\n  hint: obtain a complete artifact exported by a compatible vm version"
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatalf("lost cause: %v", err)
			}
			found := false
			for cause := err; cause != nil; cause = errors.Unwrap(cause) {
				if strings.Contains(cause.Error(), tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing specific cause %q: %v", tc.want, err)
			}
			images, listErr := destination.ListImages(t.Context())
			if listErr != nil || len(images) != 0 {
				t.Fatalf("published images = %v, %v", images, listErr)
			}
		})
	}
}
