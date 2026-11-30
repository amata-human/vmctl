// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"net/http/httptest"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestServiceV3RoundTripsMixedThreeLayerChain(t *testing.T) {
	const (
		chunkSize = int64(40 << 10)
		overage   = int64(1 << 10)
	)
	path, source := writeMixedVMI(t, []int64{8 << 10, chunkSize + overage, chunkSize})
	prepared, cleanup, err := imageFromVMIWithPolicy(path, source[2].Hash, source[2].Arch, chunkPolicy{
		payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	config, err := prepared.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	var chain registryManifestV3
	if err := decodeRegistryManifest(config.Config.Labels[LabelArtifactManifest], &chain); err != nil {
		t.Fatal(err)
	}
	counts := make([]int, len(chain.Layers))
	for index := range chain.Layers {
		counts[index] = chain.Layers[index].BlobCount
	}
	if config.Config.Labels[LabelArtifactSchema] != ArtifactSchema || chain.ChunkSizeBytes != chunkSize || !reflect.DeepEqual(counts, []int{1, 2, 1}) {
		t.Fatalf("v3 chain = %#v, labels = %#v", chain, config.Config.Labels)
	}
	manifest, err := prepared.Manifest()
	if err != nil || len(manifest.Layers) != 4 || len(config.RootFS.DiffIDs) != 4 {
		t.Fatalf("physical OCI blobs = %d/%d, %v", len(manifest.Layers), len(config.RootFS.DiffIDs), err)
	}

	server := httptest.NewServer(registry.New())
	defer server.Close()
	reference, err := ParseReference(strings.TrimPrefix(server.URL, "http://")+"/team/mixed:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(reference, prepared); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "mixed.vmi")
	metadata, err := (Service{}).Pull(t.Context(), reference, destination)
	if err != nil {
		t.Fatal(err)
	}
	if len(metadata.Blobs) != 4 {
		t.Fatalf("pull metadata blobs = %#v", metadata.Blobs)
	}
	file, err := os.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	bundle, readErr := imageartifact.ReadBundle(file, t.TempDir())
	readErr = errors.Join(readErr, file.Close())
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(bundle.Layers) != 3 || bundle.Image.Hash != source[2].Hash {
		t.Fatalf("logical pulled chain = %#v", bundle.Layers)
	}
	for index := range source {
		if bundle.Layers[index].Hash != source[index].Hash || bundle.Layers[index].ParentHash != source[index].ParentHash {
			t.Fatalf("logical layer %d = %#v, want %#v", index, bundle.Layers[index], source[index])
		}
	}
}

func TestReconstructLogicalLayerPreservesSparseAllocation(t *testing.T) {
	const (
		chunkSize   = int64(1 << 20)
		logicalSize = 3 * chunkSize
	)
	payload := make([]byte, logicalSize)
	copy(payload, []byte("begin"))
	copy(payload[len(payload)-3:], []byte("end"))
	diskPath := filepath.Join(t.TempDir(), "source.qcow2")
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	image := domain.Image{
		DiskPath: diskPath, Format: "qcow2", Arch: "x86_64",
		SizeBytes: logicalSize, VirtualSizeBytes: 8 << 30,
		ContentDigest: fmt.Sprintf("sha256:%x", digest), Managed: true,
		IdentityVersion: imageartifact.CPUModelIdentityVersion,
	}
	var err error
	image.Hash, err = imageartifact.Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := imageartifact.DescribeLayers([]domain.Image{image})
	if err != nil {
		t.Fatal(err)
	}

	archives := make([]string, 3)
	blobs := make([]physicalBlob, 3)
	for part := range 3 {
		archives[part] = filepath.Join(t.TempDir(), fmt.Sprintf("part-%d.tar.gz", part))
		file, err := os.OpenFile(archives[part], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		writeErr := imageartifact.WriteLayerPart(file, image, part, int64(part)*chunkSize, chunkSize)
		writeErr = errors.Join(writeErr, file.Close())
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		blobs[part] = physicalBlob{logicalLayer: 0, part: part, payloadSize: chunkSize}
	}

	reconstructed, err := reconstructLogicalLayer(t.Context(), layers[0], chunkSize, blobs, archives, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(reconstructed.DiskPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatal("reconstructed OCI layer differs from its logical byte stream")
	}
	if allocated := registryAllocatedBytes(t, reconstructed.DiskPath); allocated >= logicalSize/4 {
		t.Fatalf("reconstructed allocation = %d bytes for %d-byte zero-filled layer", allocated, logicalSize)
	}
}

func TestServiceV3ReadsObjectsWithDifferentChunkSizes(t *testing.T) {
	payload := make([]byte, 257)
	for index := range payload {
		payload[index] = byte(index % 251)
	}
	path, source := writePayloadVMI(t, payload)
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	var digests []string
	for index, chunkSize := range []int64{31, 47} {
		prepared, cleanup, err := imageFromVMIWithPolicy(path, source.Hash, source.Arch, chunkPolicy{
			payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount,
		})
		if err != nil {
			t.Fatal(err)
		}
		reference, err := ParseReference(fmt.Sprintf("%s/team/cross-client:v%d", host, index), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(reference, prepared); err != nil {
			t.Fatal(err)
		}
		digest, err := prepared.Digest()
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, digest.String())
		destination := filepath.Join(t.TempDir(), fmt.Sprintf("client-%d.vmi", index))
		metadata, err := (Service{}).Pull(t.Context(), reference, destination)
		if err != nil {
			t.Fatal(err)
		}
		if metadata.VMHash != source.Hash {
			t.Fatalf("chunk size %d VM hash = %s", chunkSize, metadata.VMHash)
		}
		if err := cleanup(); err != nil {
			t.Fatal(err)
		}
	}
	if digests[0] == digests[1] {
		t.Fatalf("different chunk sizes produced one manifest digest %s", digests[0])
	}
}

func TestServiceV3BoundaryPayloadsRoundTrip(t *testing.T) {
	const chunkSize = int64(4 << 10)
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	tests := []struct {
		name      string
		size      int64
		blobCount int
	}{
		{"exact", chunkSize, 1},
		{"plus-one", chunkSize + 1, 2},
		{"twice-exact", 2 * chunkSize, 2},
		{"twice-plus-one", 2*chunkSize + 1, 3},
	}
	for _, test := range tests {
		for _, compressible := range []bool{true, false} {
			name := fmt.Sprintf("%s/compressible-%t", test.name, compressible)
			t.Run(name, func(t *testing.T) {
				payload := make([]byte, test.size)
				if !compressible {
					for index := range payload {
						payload[index] = byte((index*31 + 17) % 251)
					}
				}
				path, source := writePayloadVMI(t, payload)
				prepared, cleanup, err := imageFromVMIWithPolicy(path, source.Hash, source.Arch, chunkPolicy{
					payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				})
				manifest, err := prepared.Manifest()
				if err != nil {
					t.Fatal(err)
				}
				if len(manifest.Layers) != test.blobCount {
					t.Fatalf("physical blob count = %d, want %d", len(manifest.Layers), test.blobCount)
				}
				reference, err := ParseReference(fmt.Sprintf("%s/team/boundary:%s-%t", host, test.name, compressible), true)
				if err != nil {
					t.Fatal(err)
				}
				if err := remote.Write(reference, prepared); err != nil {
					t.Fatal(err)
				}
				destination := filepath.Join(t.TempDir(), "roundtrip.vmi")
				metadata, err := (Service{}).Pull(t.Context(), reference, destination)
				if err != nil {
					t.Fatal(err)
				}
				if metadata.VMHash != source.Hash || len(metadata.Blobs) != test.blobCount {
					t.Fatalf("round-trip metadata = %#v", metadata)
				}
			})
		}
	}
}

func TestServiceMigratesV2TagAndReusesWholeLayerBlob(t *testing.T) {
	path, source := writePayloadVMI(t, []byte("unchanged whole registry layer"))
	v2Image, cleanup := prepareTestV2Image(t, path, source.Hash, source.Arch)
	defer cleanup()
	v2Manifest, err := v2Image.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	v2Digest, err := v2Image.Digest()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(registry.New())
	defer server.Close()
	reference, err := ParseReference(strings.TrimPrefix(server.URL, "http://")+"/team/migrate:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(reference, v2Image); err != nil {
		t.Fatal(err)
	}
	v2Destination := filepath.Join(t.TempDir(), "v2.vmi")
	if _, err := (Service{}).Pull(t.Context(), reference, v2Destination); err != nil {
		t.Fatalf("pull retained v2 object: %v", err)
	}
	if _, err := (Service{}).Push(t.Context(), reference, path, source.Hash, source.Arch, false); err == nil {
		t.Fatal("v3 push moved a v2 tag without --replace")
	} else {
		var conflict *TagConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("v3 migration error = %T %v", err, err)
		}
	}
	v3Metadata, err := (Service{}).Push(t.Context(), reference, path, source.Hash, source.Arch, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(v3Metadata.Blobs) != 1 || v3Metadata.Blobs[0].Digest != v2Manifest.Layers[0].Digest.String() {
		t.Fatalf("v3 whole blob = %#v, v2 digest = %s", v3Metadata.Blobs, v2Manifest.Layers[0].Digest)
	}
	retained := reference.Context().Digest(v2Digest.String())
	retainedDestination := filepath.Join(t.TempDir(), "retained-v2.vmi")
	if _, err := (Service{}).Pull(t.Context(), retained, retainedDestination); err != nil {
		t.Fatalf("pull retained v2 digest: %v", err)
	}
}

func writePayloadVMI(t *testing.T, payload []byte) (string, domain.Image) {
	t.Helper()
	diskPath := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	image := domain.Image{
		Tag: "test/image", Version: 1, CreatedAt: time.Unix(1, 0).UTC(),
		DiskPath: diskPath, Format: "raw", Arch: "x86_64", SizeBytes: int64(len(payload)),
		ContentDigest: fmt.Sprintf("sha256:%x", digest), Managed: true,
		IdentityVersion: imageartifact.CPUModelIdentityVersion,
	}
	var err error
	image.Hash, err = imageartifact.Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.vmi")
	writeTestBundle(t, path, image, []domain.Image{image})
	return path, image
}

func registryAllocatedBytes(t *testing.T, path string) int64 {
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

func writeMixedVMI(t *testing.T, sizes []int64) (string, []domain.Image) {
	t.Helper()
	chain := make([]domain.Image, len(sizes))
	for index, size := range sizes {
		payload := bytes.Repeat([]byte{byte(index + 1)}, int(size))
		diskPath := filepath.Join(t.TempDir(), fmt.Sprintf("disk-%d.qcow2", index))
		if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(payload)
		chain[index] = domain.Image{
			Tag: "test/mixed", Version: 1, CreatedAt: time.Unix(1, 0).UTC(),
			DiskPath: diskPath, Format: "qcow2", Arch: "x86_64",
			VirtualSizeBytes: int64(index+1) << 30, SizeBytes: size,
			ContentDigest: fmt.Sprintf("sha256:%x", digest), Managed: true,
			IdentityVersion: imageartifact.CPUModelIdentityVersion,
		}
		if index > 0 {
			chain[index].ParentHash = chain[index-1].Hash
		}
		var err error
		chain[index].Hash, err = imageartifact.Hash(chain[index])
		if err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "mixed.vmi")
	writeTestBundle(t, path, chain[len(chain)-1], chain)
	return path, chain
}

func writeTestBundle(t *testing.T, path string, image domain.Image, chain []domain.Image) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := imageartifact.Write(file, image, chain)
	writeErr = errors.Join(writeErr, file.Close())
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}

func prepareTestV2Image(t *testing.T, path, vmHash, architecture string) (v1.Image, func()) {
	t.Helper()
	temporary := t.TempDir()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	bundle, readErr := imageartifact.ReadBundle(file, filepath.Join(temporary, "bundle"))
	readErr = errors.Join(readErr, file.Close())
	if readErr != nil {
		t.Fatal(readErr)
	}
	layers, err := imageartifact.DescribeLayers(bundle.Layers)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(registryManifestV2{Schema: RegistryV2ArtifactSchema, TopHash: vmHash, Layers: layers})
	if err != nil {
		t.Fatal(err)
	}
	ociLayers := make([]v1.Layer, len(bundle.Layers))
	for index, artifact := range bundle.Layers {
		archive := filepath.Join(temporary, fmt.Sprintf("v2-%d.tar.gz", index))
		output, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		writeErr := imageartifact.WriteLayer(output, artifact)
		writeErr = errors.Join(writeErr, output.Close())
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		ociLayers[index], err = tarball.LayerFromFile(archive, tarball.WithMediaType(types.MediaType(compress.OCILayerMediaType)))
		if err != nil {
			t.Fatal(err)
		}
	}
	image, err := mutate.AppendLayers(empty.Image, ociLayers...)
	if err != nil {
		t.Fatal(err)
	}
	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	config.OS, config.Architecture = "linux", toOCIArchitecture(architecture)
	config.Config.Labels = map[string]string{
		LabelArtifactHash: vmHash, LabelArtifactSchema: RegistryV2ArtifactSchema,
		LabelArtifactManifest: string(encoded),
	}
	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}
	image = mutate.ConfigMediaType(image, types.OCIConfigJSON)
	return mutate.MediaType(image, types.OCIManifestSchema1), func() {}
}
