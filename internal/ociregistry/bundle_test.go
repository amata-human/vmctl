// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestDirectBundlePreservesOCIManifestAndDiskContents(t *testing.T) {
	for _, chunkSize := range []int64{40 << 10, registryChunkPayloadSize} {
		t.Run(strconv.FormatInt(chunkSize, 10), func(t *testing.T) {
			path, chain := writeMixedVMI(t, []int64{8 << 10, 41 << 10, 40 << 10})
			top := chain[len(chain)-1]
			bundle := imageartifact.Bundle{Image: top, Layers: chain, Source: imageartifact.Source{
				Name: top.Tag, Version: top.Version, CreatedAt: top.CreatedAt, BuildInput: top.BuildInput,
			}}
			policy := chunkPolicy{payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount}
			legacy, cleanup, err := imageFromVMIWithPolicy(path, top.Hash, top.Arch, policy)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := cleanup(); err != nil {
					t.Error(err)
				}
			})
			direct, err := imageFromBundle(t.Context(), bundle, t.TempDir(), policy)
			if err != nil {
				t.Fatal(err)
			}
			want, err := legacy.RawManifest()
			if err != nil {
				t.Fatal(err)
			}
			got, err := direct.RawManifest()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("direct transfer changed OCI manifest:\n%s\nwant:\n%s", got, want)
			}
			reference, err := ParseReference(newTestRegistry(t)+"/team/direct:v1", true)
			if err != nil {
				t.Fatal(err)
			}
			if err := remote.Write(reference, direct); err != nil {
				t.Fatal(err)
			}
			workspace := t.TempDir()
			pulled, metadata, err := (Service{}).PullBundle(t.Context(), reference, workspace)
			if err != nil {
				t.Fatal(err)
			}
			if metadata.VMHash != top.Hash || len(pulled.Layers) != len(chain) {
				t.Fatalf("pulled chain = %#v, metadata = %#v", pulled, metadata)
			}
			for index, source := range chain {
				want, err := os.ReadFile(source.DiskPath)
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(pulled.Layers[index].DiskPath)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) || pulled.Layers[index].Hash != source.Hash {
					t.Fatalf("layer %d changed during direct transfer", index)
				}
			}
			archives, err := filepath.Glob(filepath.Join(workspace, "*.vmi"))
			if err != nil {
				t.Fatal(err)
			}
			if len(archives) != 0 {
				t.Fatalf("direct pull rebuilt VMI archives: %v", archives)
			}
		})
	}
}

func TestDirectBundlePushReusesExistingManifest(t *testing.T) {
	path, hash := writeTestVMI(t, "existing registry image")
	reference, err := ParseReference(newTestRegistry(t)+"/team/existing:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{}
	want, err := service.Push(t.Context(), reference, path, hash, "x86_64", false)
	if err != nil {
		t.Fatal(err)
	}
	bundle, _, err := service.PullBundle(t.Context(), reference, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := service.PushBundle(t.Context(), reference, bundle, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("direct repush metadata = %#v, want %#v", got, want)
	}
}

func TestImageFromBundleRejectsInvalidChainBeforeWriting(t *testing.T) {
	_, chain := writeMixedVMI(t, []int64{1024})
	top := chain[0]
	bundle := imageartifact.Bundle{Image: top, Layers: chain, Source: imageartifact.Source{
		Name: top.Tag, Version: top.Version, CreatedAt: top.CreatedAt,
	}}
	for _, test := range []struct {
		name string
		edit func(*imageartifact.Bundle)
	}{
		{"missing-layers", func(b *imageartifact.Bundle) { b.Layers = nil }},
		{"changed-top", func(b *imageartifact.Bundle) { b.Image.Arch = "aarch64" }},
		{"invalid-provenance", func(b *imageartifact.Bundle) { b.Source.Name = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := bundle
			test.edit(&candidate)
			directory := t.TempDir()
			if _, err := imageFromBundle(t.Context(), candidate, directory, productionChunkPolicy()); err == nil {
				t.Fatal("invalid bundle was accepted")
			}
			entries, err := os.ReadDir(directory)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("invalid bundle left partial blobs: %v", entries)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := imageFromBundle(ctx, bundle, t.TempDir(), productionChunkPolicy()); err != context.Canceled {
		t.Fatalf("canceled preparation error = %v", err)
	}
}

func TestDirectBundleRejectsChangedContentBeforeUpload(t *testing.T) {
	for _, chunkSize := range []int64{40 << 10, registryChunkPayloadSize} {
		t.Run(strconv.FormatInt(chunkSize, 10), func(t *testing.T) {
			_, chain := writeMixedVMI(t, []int64{41 << 10})
			top := chain[0]
			bundle := imageartifact.Bundle{Image: top, Layers: chain, Source: imageartifact.Source{
				Name: top.Tag, Version: top.Version, CreatedAt: top.CreatedAt,
			}}
			payload := bytes.Repeat([]byte{9}, int(top.SizeBytes))
			if err := os.WriteFile(top.DiskPath, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := imageFromBundle(t.Context(), bundle, t.TempDir(), chunkPolicy{payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount})
			want := fmt.Sprintf("prepared image layer digest is sha256:%x; expected %s", sha256.Sum256(payload), top.ContentDigest)
			if top.SizeBytes <= chunkSize {
				want = fmt.Sprintf("prepare registry image layer %q blob 0: image layer digest is sha256:%x; expected %s", top.Hash, sha256.Sum256(payload), top.ContentDigest)
			}
			if err == nil || err.Error() != want {
				t.Fatalf("changed disk error = %v; want %s", err, want)
			}
		})
	}
}
