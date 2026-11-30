// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestServicePushPullAndTagReplacement(t *testing.T) {
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	reference, err := ParseReference(host+"/team/ubuntu-vm:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{}
	firstPath, firstHash := writeTestVMI(t, "first disk")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	first, err := service.Push(ctx, reference, firstPath, firstHash, "x86_64", false)
	if err != nil {
		t.Fatal(err)
	}
	if first.ManifestDigest == "" || first.VMHash != firstHash || first.Arch != "x86_64" || first.BuildInput == nil {
		t.Fatalf("push metadata = %#v", first)
	}
	inspected, err := service.Inspect(ctx, reference)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.ManifestDigest != first.ManifestDigest || inspected.VMHash != firstHash || inspected.BuildInput == nil || inspected.BuildInput.Hash != first.BuildInput.Hash {
		t.Fatalf("inspected metadata = %#v, pushed %#v", inspected, first)
	}
	repeated, err := service.Push(ctx, reference, firstPath, firstHash, "x86_64", false)
	if err != nil || repeated.ManifestDigest != first.ManifestDigest {
		t.Fatalf("repeated push = %#v, %v", repeated, err)
	}

	secondPath, secondHash := writeTestVMI(t, "different disk")
	if _, err := service.Push(ctx, reference, secondPath, secondHash, "x86_64", false); err == nil {
		t.Fatal("push moved an existing tag without replacement")
	} else {
		var conflict *TagConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("push error = %T %v", err, err)
		}
	}
	second, err := service.Push(ctx, reference, secondPath, secondHash, "x86_64", true)
	if err != nil || second.ManifestDigest == first.ManifestDigest {
		t.Fatalf("replacement push = %#v, %v", second, err)
	}

	pulledPath := filepath.Join(t.TempDir(), "pulled.vmi")
	pulled, err := service.Pull(ctx, reference, pulledPath)
	if err != nil {
		t.Fatal(err)
	}
	if pulled.VMHash != secondHash || pulled.ManifestDigest != second.ManifestDigest || pulled.BuildInput == nil {
		t.Fatalf("pull metadata = %#v", pulled)
	}
	file, err := os.Open(pulledPath)
	if err != nil {
		t.Fatal(err)
	}
	image, _, readErr := imageartifact.Read(file, filepath.Join(t.TempDir(), "disk.raw"))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || image.Hash != secondHash || image.BuildInput == nil || image.BuildInput.Hash != pulled.BuildInput.Hash {
		t.Fatalf("pulled artifact = %#v, read=%v close=%v", image, readErr, closeErr)
	}
}

func TestServicePublishesNeutralIndependentQcowLayers(t *testing.T) {
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	reference, err := ParseReference(host+"/team/layered:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	path, root, child := writeLayeredTestVMI(t)
	service := Service{}
	metadata, err := service.Push(t.Context(), reference, path, child.Hash, child.Arch, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(metadata.Blobs) != 2 || metadata.VMHash != child.Hash {
		t.Fatalf("push metadata = %#v", metadata)
	}
	remoteImage, err := remote.Image(reference)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := remoteImage.Manifest()
	if err != nil || len(manifest.Layers) != 2 {
		t.Fatalf("OCI layers = %#v, %v", manifest, err)
	}
	if manifest.MediaType != types.OCIManifestSchema1 || manifest.Config.MediaType != types.OCIConfigJSON {
		t.Fatalf("OCI media types = manifest %q, config %q", manifest.MediaType, manifest.Config.MediaType)
	}
	rawConfig, err := remoteImage.RawConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawConfig), "awrenn") {
		t.Fatalf("OCI config contains user-specific metadata: %s", rawConfig)
	}
	config, err := remoteImage.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if config.Config.Labels[LabelArtifactSchema] != ArtifactSchema || config.Config.Labels[LabelArtifactHash] != child.Hash || config.Config.Labels[LabelArtifactManifest] == "" {
		t.Fatalf("OCI labels = %#v", config.Config.Labels)
	}
	pulledPath := filepath.Join(t.TempDir(), "layered.vmi")
	pulled, err := service.Pull(t.Context(), reference, pulledPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(pulled.Blobs) != 2 {
		t.Fatalf("pull metadata = %#v", pulled)
	}
	file, err := os.Open(pulledPath)
	if err != nil {
		t.Fatal(err)
	}
	bundle, readErr := imageartifact.ReadBundle(file, t.TempDir())
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || len(bundle.Layers) != 2 || bundle.Layers[0].Hash != root.Hash || bundle.Layers[0].CPUModel != root.CPUModel || bundle.Image.Hash != child.Hash || bundle.Image.CPUModel != child.CPUModel {
		t.Fatalf("pulled bundle = %#v, read=%v close=%v", bundle, readErr, closeErr)
	}
}

func TestServicePullsLegacySingleLayerObject(t *testing.T) {
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	reference, err := ParseReference(host+"/team/legacy:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	path, imageHash := writeLegacyTestVMI(t)
	layer, err := tarball.LayerFromFile(path, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		t.Fatal(err)
	}
	remoteImage, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	config, err := remoteImage.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	config.OS, config.Architecture = "linux", "amd64"
	config.Config.Labels = map[string]string{
		legacyLabelArtifactHash: imageHash, legacyLabelArtifactSchema: LegacyRegistryArtifactSchema,
	}
	remoteImage, err = mutate.ConfigFile(remoteImage, config)
	if err != nil {
		t.Fatal(err)
	}
	remoteImage = mutate.MediaType(remoteImage, types.OCIManifestSchema1)
	if err := remote.Write(reference, remoteImage); err != nil {
		t.Fatal(err)
	}
	inspected, err := (Service{}).Inspect(t.Context(), reference)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.VMHash != imageHash || len(inspected.Blobs) != 1 {
		t.Fatalf("legacy inspect metadata = %#v", inspected)
	}
	destination := filepath.Join(t.TempDir(), "legacy.vmi")
	metadata, err := (Service{}).Pull(t.Context(), reference, destination)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.VMHash != imageHash || len(metadata.Blobs) != 1 {
		t.Fatalf("legacy metadata = %#v", metadata)
	}
	file, err := os.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	image, _, readErr := imageartifact.Read(file, filepath.Join(t.TempDir(), "disk.raw"))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || image.Hash != imageHash {
		t.Fatalf("legacy image = %#v, read=%v close=%v", image, readErr, closeErr)
	}
}

func TestMetadataForImageRejectsVMHashThatDisagreesWithChain(t *testing.T) {
	path, imageHash := writeTestVMI(t, "registry hash mismatch")
	image, cleanup, err := imageFromVMI(t.Context(), path, imageHash, "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	_, err = metadataForImage(image, "sha256:"+strings.Repeat("f", 64), "x86_64")
	if err == nil || !strings.Contains(err.Error(), "manifest does not match its config") {
		t.Fatalf("metadataForImage() error = %v", err)
	}
}

func writeTestVMI(t *testing.T, contents string) (string, string) {
	t.Helper()
	payload := bytes.Repeat([]byte(contents+"\x00"), 64)
	diskPath := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	diskDigest := sha256.Sum256(payload)
	image := domain.Image{
		Tag: "ubuntu/worker", Version: 1, DiskPath: diskPath, Format: "raw",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 2048, SizeBytes: int64(len(payload)),
		ContentDigest: fmt.Sprintf("sha256:%x", diskDigest), Managed: true,
		IdentityVersion: imageartifact.CPUModelIdentityVersion, CreatedAt: time.Unix(0, 0).UTC(),
	}
	metadata, err := buildinput.New(buildinput.Manifest{
		Schema: buildinput.Schema,
		Inputs: []buildinput.Input{{
			Kind: "file", Path: "Image.pkr.hcl", Mode: "0600",
			Hash: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	image.BuildInput = &metadata

	image.Hash, err = imageartifact.Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.vmi")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := imageartifact.Write(file, image)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write test artifact: %v, %v", writeErr, closeErr)
	}
	return path, image.Hash
}

func writeLayeredTestVMI(t *testing.T) (string, domain.Image, domain.Image) {
	t.Helper()
	rootPayload := []byte("root qcow sectors")
	childPayload := []byte("child qcow sectors")
	rootPath := filepath.Join(t.TempDir(), "root.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(rootPath, rootPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, childPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	rootDigest := sha256.Sum256(rootPayload)
	root := domain.Image{
		DiskPath: rootPath, Format: "qcow2", Arch: "x86_64", CPUModel: "qemu64", VirtualSizeBytes: 8 << 30,
		SizeBytes: int64(len(rootPayload)), ContentDigest: fmt.Sprintf("sha256:%x", rootDigest),
		Managed: true, IdentityVersion: imageartifact.CPUModelIdentityVersion,
	}
	var err error
	root.Hash, err = imageartifact.Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	childDigest := sha256.Sum256(childPayload)
	child := domain.Image{
		Tag: "team/app", Version: 1, CreatedAt: time.Unix(1, 0).UTC(), ParentHash: root.Hash,
		DiskPath: childPath, Format: "qcow2", Arch: "x86_64", CPUModel: "max", VirtualSizeBytes: 12 << 30,
		SizeBytes: int64(len(childPayload)), ContentDigest: fmt.Sprintf("sha256:%x", childDigest),
		Managed: true, IdentityVersion: imageartifact.CPUModelIdentityVersion,
	}
	child.Hash, err = imageartifact.Hash(child)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "layered.vmi")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := imageartifact.Write(file, child, []domain.Image{root, child})
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write layered artifact: %v, %v", writeErr, closeErr)
	}
	return path, root, child
}

func writeLegacyTestVMI(t *testing.T) (string, string) {
	t.Helper()
	payload := []byte("legacy disk")
	digest := sha256.Sum256(payload)
	image := domain.Image{
		Format: "raw", Arch: "x86_64", SizeBytes: int64(len(payload)),
		ContentDigest: fmt.Sprintf("sha256:%x", digest), IdentityVersion: imageartifact.LegacyIdentityVersion,
	}
	var err error
	image.Hash, err = imageartifact.Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	manifest := imageartifact.Manifest{
		Schema: imageartifact.LegacySchema, IdentityVersion: imageartifact.LegacyIdentityVersion,
		Hash: image.Hash, Source: imageartifact.Source{Name: "legacy", Version: 1, CreatedAt: time.Unix(1, 0).UTC()},
		Disk:     imageartifact.Disk{Name: "disk.raw", Format: "raw", SizeBytes: int64(len(payload)), ContentDigest: image.ContentDigest},
		Hardware: imageartifact.Hardware{Arch: image.Arch},
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legacy.vmi")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	for _, entry := range []struct {
		name string
		data []byte
	}{{"manifest.json", encoded}, {"disk.raw", payload}} {
		if err := tw.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o600, Size: int64(len(entry.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path, image.Hash
}
