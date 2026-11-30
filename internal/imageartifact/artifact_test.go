// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package imageartifact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestHashExcludesLocalVersionIdentity(t *testing.T) {
	base := domain.Image{
		ID: "first", Tag: "ubuntu", Version: 1, DiskPath: "/one", CreatedAt: time.Unix(1, 0),
		Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048,
		ContentDigest: "sha256:" + strings.Repeat("a", 64),
	}
	other := base
	other.ID, other.Tag, other.Version, other.DiskPath, other.CreatedAt = "second", "renamed", 42, "/two", time.Unix(99, 0)
	firstHash, err := Hash(base)
	if err != nil {
		t.Fatal(err)
	}
	secondHash, err := Hash(other)
	if err != nil {
		t.Fatal(err)
	}
	if firstHash != secondHash {
		t.Fatalf("local identity changed hash: %q != %q", firstHash, secondHash)
	}
	other.MemoryMiB++
	changedHash, err := Hash(other)
	if err != nil {
		t.Fatal(err)
	}
	if changedHash == firstHash {
		t.Fatal("functional metadata did not change hash")
	}
	other = base
	other.CPUModel = "max"
	changedHash, err = Hash(other)
	if err != nil {
		t.Fatal(err)
	}
	if changedHash == firstHash {
		t.Fatal("CPU model did not change hash")
	}
}

func TestHashRetainsVersionThreeCompatibility(t *testing.T) {
	image := domain.Image{
		Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048,
		ContentDigest: "sha256:" + strings.Repeat("a", 64), IdentityVersion: LayeredIdentityVersion,
	}
	if _, err := Hash(image); err != nil {
		t.Fatal(err)
	}
	image.CPUModel = "max"
	if _, err := Hash(image); err == nil || !strings.Contains(err.Error(), "does not support a CPU model") {
		t.Fatalf("Hash error = %v", err)
	}
}

func TestDescribeLayersRejectsMissingInheritedCPUModel(t *testing.T) {
	root := domain.Image{
		Format: "qcow2", Arch: "x86_64", CPUModel: "max", VirtualSizeBytes: 1 << 30,
		ContentDigest: "sha256:" + strings.Repeat("a", 64), IdentityVersion: CPUModelIdentityVersion,
	}
	var err error
	root.Hash, err = Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	child := domain.Image{
		ParentHash: root.Hash, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 1 << 30,
		ContentDigest: "sha256:" + strings.Repeat("b", 64), IdentityVersion: CPUModelIdentityVersion,
	}
	child.Hash, err = Hash(child)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DescribeLayers([]domain.Image{root, child}); err == nil || !strings.Contains(err.Error(), "does not inherit its parent CPU model") {
		t.Fatalf("DescribeLayers error = %v", err)
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "disk.qcow2")
	payload := bytes.Repeat([]byte("disk payload\x00"), 1024)
	if err := os.WriteFile(sourcePath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{
		Tag: "demo/base", Version: 3, DiskPath: sourcePath, Format: "qcow2",
		Arch: "x86_64", CPUModel: "max", CPUs: 4, MemoryMiB: 4096, SSHUser: "ubuntu",
		SizeBytes: int64(len(payload)), ContentDigest: digest(payload), Managed: true,
		IdentityVersion: CPUModelIdentityVersion, CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	hash, err := Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	image.Hash = hash
	var archive bytes.Buffer
	if err := Write(&archive, image); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "imported.qcow2")
	got, source, err := Read(bytes.NewReader(archive.Bytes()), destination)
	if err != nil {
		t.Fatal(err)
	}
	if got.Hash != image.Hash || got.ContentDigest != image.ContentDigest || got.Format != image.Format || got.CPUModel != image.CPUModel {
		t.Fatalf("imported image = %#v", got)
	}
	if source.Name != image.Tag || source.Version != image.Version || !source.CreatedAt.Equal(image.CreatedAt) {
		t.Fatalf("source provenance = %#v", source)
	}
	data, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("imported disk mismatch: %v", err)
	}
}

func TestWriteReadRoundTripReconstructsSparseDisk(t *testing.T) {
	const logicalSize = 8 << 20
	payload := make([]byte, logicalSize)
	copy(payload, []byte("begin"))
	copy(payload[len(payload)-3:], []byte("end"))
	sourcePath := filepath.Join(t.TempDir(), "sparse.qcow2")
	if err := os.WriteFile(sourcePath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{
		Tag: "demo/sparse", Version: 1, DiskPath: sourcePath, Format: "qcow2",
		Arch: "x86_64", SizeBytes: int64(len(payload)), ContentDigest: digest(payload),
		Managed: true, IdentityVersion: CPUModelIdentityVersion, CreatedAt: time.Now().UTC(),
	}
	var err error
	image.Hash, err = Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := Write(&archive, image); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(t.TempDir(), "imported.qcow2")
	got, _, err := Read(bytes.NewReader(archive.Bytes()), destination)
	if err != nil {
		t.Fatal(err)
	}
	if got.SizeBytes != logicalSize || got.ContentDigest != image.ContentDigest {
		t.Fatalf("imported sparse image = %#v", got)
	}
	data, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatal("imported sparse disk differs from its logical byte stream")
	}
	if allocated := artifactAllocatedBytes(t, destination); allocated >= logicalSize/8 {
		t.Fatalf("imported allocation = %d bytes for %d-byte zero-filled disk", allocated, logicalSize)
	}
}

func TestWriteReadRetainsVersionThreeArtifactCompatibility(t *testing.T) {
	payload := []byte("version three disk")
	path := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{
		Tag: "demo/legacy-layer", Version: 1, DiskPath: path, Format: "qcow2",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 2048, SizeBytes: int64(len(payload)),
		ContentDigest: digest(payload), IdentityVersion: LayeredIdentityVersion,
		CreatedAt: time.Unix(1, 0).UTC(),
	}
	var err error
	image.Hash, err = Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := Write(&archive, image); err != nil {
		t.Fatal(err)
	}
	got, _, err := Read(bytes.NewReader(archive.Bytes()), filepath.Join(t.TempDir(), "imported.qcow2"))
	if err != nil {
		t.Fatal(err)
	}
	if got.IdentityVersion != LayeredIdentityVersion || got.Hash != image.Hash || got.CPUModel != "" {
		t.Fatalf("version-three image = %#v", got)
	}
}

func TestWriteReadLayeredBundleRoundTrip(t *testing.T) {
	rootPayload := []byte("root qcow")
	childPayload := []byte("child differing sectors")
	rootPath := filepath.Join(t.TempDir(), "root.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(rootPath, rootPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, childPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	root := domain.Image{
		DiskPath: rootPath, Format: "qcow2", Arch: "x86_64", CPUModel: "qemu64",
		SizeBytes: int64(len(rootPayload)), VirtualSizeBytes: 8 << 30,
		ContentDigest: digest(rootPayload), IdentityVersion: CPUModelIdentityVersion,
	}
	var err error
	root.Hash, err = Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	child := domain.Image{
		Tag: "demo/app", Version: 2, CreatedAt: time.Unix(10, 0).UTC(),
		ParentHash: root.Hash, DiskPath: childPath, Format: "qcow2", Arch: "x86_64", CPUModel: "max",
		SizeBytes: int64(len(childPayload)), VirtualSizeBytes: 12 << 30,
		ContentDigest: digest(childPayload), IdentityVersion: CPUModelIdentityVersion,
	}
	buildMetadata, err := buildinput.New(buildinput.Manifest{
		Schema: buildinput.Schema, ParentOutputHash: root.Hash,
		Inputs: []buildinput.Input{{Kind: "file", Path: "Image.pkr.hcl", Mode: "0600", Hash: digest([]byte("recipe"))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	child.BuildInput = &buildMetadata
	child.Hash, err = Hash(child)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := Write(&archive, child, []domain.Image{root, child}); err != nil {
		t.Fatal(err)
	}
	bundle, err := ReadBundle(bytes.NewReader(archive.Bytes()), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Image.Hash != child.Hash || len(bundle.Layers) != 2 || bundle.Layers[0].CPUModel != "qemu64" || bundle.Layers[1].CPUModel != "max" || bundle.Layers[1].ParentHash != root.Hash || bundle.Image.BuildInput == nil || bundle.Image.BuildInput.Hash != buildMetadata.Hash {
		t.Fatalf("bundle = %#v", bundle)
	}
	for index, payload := range [][]byte{rootPayload, childPayload} {
		data, err := os.ReadFile(bundle.Layers[index].DiskPath)
		if err != nil || !bytes.Equal(data, payload) {
			t.Fatalf("layer %d = %q, %v", index, data, err)
		}
	}
}

func TestReadRejectsTruncatedArtifact(t *testing.T) {
	payload := []byte("disk")
	path := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{Tag: "base", Version: 1, DiskPath: path, Format: "raw", Arch: "x86_64", SizeBytes: int64(len(payload)), ContentDigest: digest(payload), IdentityVersion: CPUModelIdentityVersion, CreatedAt: time.Now().UTC()}
	hash, err := Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	image.Hash = hash
	var archive bytes.Buffer
	if err := Write(&archive, image); err != nil {
		t.Fatal(err)
	}
	data := archive.Bytes()
	_, _, err = Read(bytes.NewReader(data[:len(data)/2]), filepath.Join(t.TempDir(), "out.raw"))
	if err == nil {
		t.Fatal("truncated artifact succeeded")
	}
}

func artifactAllocatedBytes(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("file information for %q does not include allocated blocks", path)
	}
	return stat.Blocks * 512
}

func TestReadRejectsTrailingData(t *testing.T) {
	payload := []byte("disk")
	path := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{Tag: "base", Version: 1, DiskPath: path, Format: "raw", Arch: "x86_64", SizeBytes: int64(len(payload)), ContentDigest: digest(payload), IdentityVersion: CPUModelIdentityVersion, CreatedAt: time.Now().UTC()}
	hash, err := Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	image.Hash = hash
	var archive bytes.Buffer
	if err := Write(&archive, image); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.WriteString("unexpected"); err != nil {
		t.Fatal(err)
	}
	_, _, err = Read(bytes.NewReader(archive.Bytes()), filepath.Join(t.TempDir(), "out.raw"))
	if err == nil || !strings.Contains(err.Error(), "trailing data") {
		t.Fatalf("Read error = %v, want trailing data", err)
	}
}

func TestReadRejectsUntrustedManifestAndArchiveContent(t *testing.T) {
	payload := []byte("verified disk")
	manifest := testManifest(t, payload)
	tests := []struct {
		name      string
		mutate    func(map[string]any)
		extraName string
		want      string
	}{
		{name: "unknown field", mutate: func(fields map[string]any) { fields["unknown"] = true }, want: "unknown field"},
		{name: "unsupported schema", mutate: func(fields map[string]any) { fields["schema"] = "vm.image/v99" }, want: "unsupported image artifact schema"},
		{name: "identity mismatch", mutate: func(fields map[string]any) { fields["hash"] = "sha256:" + strings.Repeat("0", 64) }, want: "identity hash"},
		{name: "disk digest mismatch", mutate: func(fields map[string]any) {
			disk := fields["disk"].(map[string]any)
			disk["contentDigest"] = "sha256:" + strings.Repeat("0", 64)
		}, want: "disk digest"},
		{name: "unexpected entry", extraName: "extra", want: "unexpected entry"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			if test.mutate != nil {
				test.mutate(fields)
			}
			encoded, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			archive := testArchive(t, encoded, manifest.Disk.Name, payload, test.extraName)
			_, _, err = Read(bytes.NewReader(archive), filepath.Join(t.TempDir(), "disk.raw"))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Read error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestReadCreatesOwnerOnlyDisk(t *testing.T) {
	payload := []byte("disk")
	manifest := testManifest(t, payload)
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "disk.raw")
	if _, _, err := Read(bytes.NewReader(testArchive(t, encoded, manifest.Disk.Name, payload, "")), destination); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("imported disk mode = %o, want 600", info.Mode().Perm())
	}
}

func TestReadRejectsOversizedCompressedTrailer(t *testing.T) {
	payload := []byte("disk")
	manifest := testManifest(t, payload)
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	archive := testArchiveWithTrailer(t, encoded, manifest.Disk.Name, payload, maxArchiveTrailerSize+1)
	_, _, err = Read(bytes.NewReader(archive), filepath.Join(t.TempDir(), "disk.raw"))
	if err == nil || !strings.Contains(err.Error(), "after the tar trailer") {
		t.Fatalf("Read error = %v, want bounded-trailer error", err)
	}
}

func testManifest(t *testing.T, payload []byte) Manifest {
	t.Helper()
	image := domain.Image{Format: "raw", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, ContentDigest: digest(payload), IdentityVersion: LegacyIdentityVersion}
	hash, err := Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	return Manifest{
		Schema: LegacySchema, IdentityVersion: LegacyIdentityVersion, Hash: hash,
		Source:   Source{Name: "base", Version: 1, CreatedAt: time.Now().UTC()},
		Disk:     Disk{Name: "disk.raw", Format: "raw", SizeBytes: int64(len(payload)), ContentDigest: image.ContentDigest},
		Hardware: Hardware{Arch: image.Arch, CPUs: image.CPUs, MemoryMiB: image.MemoryMiB},
	}
}

func testArchive(t *testing.T, manifest []byte, diskName string, payload []byte, extraName string) []byte {
	t.Helper()
	var result bytes.Buffer
	gz := gzip.NewWriter(&result)
	tw := tar.NewWriter(gz)
	entries := []struct {
		name string
		data []byte
	}{{manifestName, manifest}, {diskName, payload}}
	if extraName != "" {
		entries = append(entries, struct {
			name string
			data []byte
		}{extraName, []byte("extra")})
	}
	for _, entry := range entries {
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
	return result.Bytes()
}

func testArchiveWithTrailer(t *testing.T, manifest []byte, diskName string, payload []byte, trailerSize int) []byte {
	t.Helper()
	var result bytes.Buffer
	gz := gzip.NewWriter(&result)
	tw := tar.NewWriter(gz)
	for _, entry := range []struct {
		name string
		data []byte
	}{{manifestName, manifest}, {diskName, payload}} {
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
	if _, err := io.CopyN(gz, bytes.NewReader(make([]byte, trailerSize)), int64(trailerSize)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
