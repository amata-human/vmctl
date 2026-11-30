// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
)

func TestPlanLayerChunksBoundaries(t *testing.T) {
	const chunkSize int64 = 64
	tests := []struct {
		size int64
		want []int64
	}{
		{0, []int64{0}},
		{1, []int64{1}},
		{chunkSize - 1, []int64{chunkSize - 1}},
		{chunkSize, []int64{chunkSize}},
		{chunkSize + 1, []int64{chunkSize, 1}},
		{2*chunkSize - 1, []int64{chunkSize, chunkSize - 1}},
		{2 * chunkSize, []int64{chunkSize, chunkSize}},
		{2*chunkSize + 1, []int64{chunkSize, chunkSize, 1}},
		{100*chunkSize - 1, append(repeatedSizes(99, chunkSize), chunkSize-1)},
		{100 * chunkSize, repeatedSizes(100, chunkSize)},
		{100*chunkSize + 1, append(repeatedSizes(100, chunkSize), 1)},
	}
	policy := chunkPolicy{payloadSize: chunkSize, maximumBlobs: 101}
	for _, test := range tests {
		t.Run(fmt.Sprint(test.size), func(t *testing.T) {
			got, err := planLayerChunks(test.size, policy)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("planLayerChunks(%d) = %v, want %v", test.size, got, test.want)
			}
		})
	}
}

func TestPlanLayerChunksRejectsInvalidBounds(t *testing.T) {
	tests := []struct {
		name   string
		size   int64
		policy chunkPolicy
	}{
		{"negative disk", -1, chunkPolicy{payloadSize: 4, maximumBlobs: 4}},
		{"disk too large", maximumReconstructedDiskSize + 1, productionChunkPolicy()},
		{"zero chunk", 1, chunkPolicy{maximumBlobs: 4}},
		{"negative chunk", 1, chunkPolicy{payloadSize: -1, maximumBlobs: 4}},
		{"chunk too large", 1, chunkPolicy{payloadSize: registryChunkPayloadSize + 1, maximumBlobs: 4}},
		{"zero blob bound", 1, chunkPolicy{payloadSize: 4}},
		{"blob bound too large", 1, chunkPolicy{payloadSize: 4, maximumBlobs: maximumPhysicalBlobCount + 1}},
		{"too many blobs", 17, chunkPolicy{payloadSize: 4, maximumBlobs: 4}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := planLayerChunks(test.size, test.policy); err == nil {
				t.Fatal("planLayerChunks() accepted invalid bounds")
			}
		})
	}
}

func TestProductionChunkPolicySupportsMaximumDisk(t *testing.T) {
	chunks, err := planLayerChunks(maximumReconstructedDiskSize, productionChunkPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != maximumPhysicalBlobCount || chunks[0] != registryChunkPayloadSize || chunks[len(chunks)-1] != registryChunkPayloadSize {
		t.Fatalf("maximum disk chunk plan = %d chunks, first=%d final=%d", len(chunks), chunks[0], chunks[len(chunks)-1])
	}
}

func TestNormalizeV3MixedThreeLayerChain(t *testing.T) {
	const (
		chunkSize = int64(40 << 10)
		overage   = int64(1 << 10)
	)
	layers := testRegistryLayers(t, []int64{8 << 10, chunkSize + overage, chunkSize})
	manifest := registryManifestV3{
		Schema: ArtifactSchema, TopHash: layers[2].Hash, ChunkSizeBytes: chunkSize,
		Layers: []registryLayerV3{
			{Metadata: layers[0], BlobCount: 1},
			{Metadata: layers[1], BlobCount: 2},
			{Metadata: layers[2], BlobCount: 1},
		},
	}
	normalized, err := normalizeV3(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(normalized.blobCounts, []int{1, 2, 1}) {
		t.Fatalf("blob counts = %v", normalized.blobCounts)
	}
	want := []physicalBlob{
		{logicalLayer: 0, payloadSize: 8 << 10, whole: true},
		{logicalLayer: 1, payloadSize: chunkSize},
		{logicalLayer: 1, part: 1, payloadSize: overage},
		{logicalLayer: 2, payloadSize: chunkSize, whole: true},
	}
	if !reflect.DeepEqual(normalized.physicalBlobs, want) {
		t.Fatalf("physical blobs = %#v, want %#v", normalized.physicalBlobs, want)
	}
}

func TestProductionChunkPolicyTreatsDecimalFourPointOneGBAsWhole(t *testing.T) {
	const decimalFourPointOneGB = int64(4_100_000_000)
	chunks, err := planLayerChunks(decimalFourPointOneGB, productionChunkPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(chunks, []int64{decimalFourPointOneGB}) {
		t.Fatalf("decimal 4.1 GB chunks = %v", chunks)
	}
}

func TestNormalizeV3AcceptsDifferentBoundedChunkSizes(t *testing.T) {
	layer := testRegistryLayers(t, []int64{97})[0]
	for _, chunkSize := range []int64{16, 24} {
		chunks, err := planLayerChunks(layer.Disk.SizeBytes, chunkPolicy{payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount})
		if err != nil {
			t.Fatal(err)
		}
		_, err = normalizeV3(registryManifestV3{
			Schema: ArtifactSchema, TopHash: layer.Hash, ChunkSizeBytes: chunkSize,
			Layers: []registryLayerV3{{Metadata: layer, BlobCount: len(chunks)}},
		})
		if err != nil {
			t.Fatalf("chunk size %d: %v", chunkSize, err)
		}
	}
}

func TestNormalizeV3RejectsBlobCountMismatch(t *testing.T) {
	layer := testRegistryLayers(t, []int64{65})[0]
	_, err := normalizeV3(registryManifestV3{
		Schema: ArtifactSchema, TopHash: layer.Hash, ChunkSizeBytes: 64,
		Layers: []registryLayerV3{{Metadata: layer, BlobCount: 1}},
	})
	if err == nil {
		t.Fatal("normalizeV3() accepted a mismatched blob count")
	}
}

func TestNormalizeV3RejectsInvalidChunkPolicyAndTotalBlobCount(t *testing.T) {
	layer := testRegistryLayers(t, []int64{65})[0]
	for _, chunkSize := range []int64{0, -1, registryChunkPayloadSize + 1} {
		_, err := normalizeV3(registryManifestV3{
			Schema: ArtifactSchema, TopHash: layer.Hash, ChunkSizeBytes: chunkSize,
			Layers: []registryLayerV3{{Metadata: layer, BlobCount: 1}},
		})
		if err == nil {
			t.Fatalf("normalizeV3() accepted chunk size %d", chunkSize)
		}
	}
	layers := testRegistryLayers(t, []int64{maximumReconstructedDiskSize, maximumReconstructedDiskSize})
	_, err := normalizeV3(registryManifestV3{
		Schema: ArtifactSchema, TopHash: layers[1].Hash, ChunkSizeBytes: registryChunkPayloadSize,
		Layers: []registryLayerV3{
			{Metadata: layers[0], BlobCount: maximumPhysicalBlobCount},
			{Metadata: layers[1], BlobCount: maximumPhysicalBlobCount},
		},
	})
	if err == nil {
		t.Fatal("normalizeV3() accepted more than the total physical blob bound")
	}
}

func TestDecodeRegistryManifestRejectsUnknownAndTrailingJSON(t *testing.T) {
	for _, encoded := range []string{
		`{"schema":"vm.image/registry/v3","unknown":true}`,
		`{"schema":"vm.image/registry/v3"}{}`,
	} {
		if err := decodeRegistryManifest(encoded, &registryManifestV3{}); err == nil {
			t.Fatalf("decodeRegistryManifest() accepted %s", encoded)
		}
	}
}

func repeatedSizes(count int, size int64) []int64 {
	result := make([]int64, count)
	for index := range result {
		result[index] = size
	}
	return result
}

func testRegistryLayers(t *testing.T, sizes []int64) []imageartifact.Layer {
	t.Helper()
	chain := make([]domain.Image, len(sizes))
	for index, size := range sizes {
		chain[index] = domain.Image{
			ParentHash: "", Format: "qcow2", Arch: "x86_64",
			VirtualSizeBytes: int64(index+1) << 30, SizeBytes: size,
			ContentDigest:   fmt.Sprintf("sha256:%064x", index+1),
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
	layers, err := imageartifact.DescribeLayers(chain)
	if err != nil {
		t.Fatal(err)
	}
	return layers
}
