// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"fmt"

	"github.com/NVIDIA/vmctl/internal/imageartifact"
)

const (
	registryChunkPayloadSize     int64 = 4 << 30
	maximumReconstructedDiskSize int64 = 16 << 40
	maximumPhysicalBlobCount           = 4096
)

type chunkPolicy struct {
	payloadSize  int64
	maximumBlobs int
}

type registryLayerV3 struct {
	Metadata  imageartifact.Layer `json:"metadata"`
	BlobCount int                 `json:"blobCount"`
}

type registryManifestV3 struct {
	Schema         string            `json:"schema"`
	TopHash        string            `json:"topHash"`
	ChunkSizeBytes int64             `json:"chunkSizeBytes"`
	Layers         []registryLayerV3 `json:"layers"`
}

type registryManifestV2 struct {
	Schema  string                `json:"schema"`
	TopHash string                `json:"topHash"`
	Layers  []imageartifact.Layer `json:"layers"`
}

type physicalBlob struct {
	logicalLayer int
	part         int
	payloadSize  int64
	whole        bool
}

type normalizedRegistryManifest struct {
	topHash       string
	chunkSize     int64
	layers        []imageartifact.Layer
	blobCounts    []int
	physicalBlobs []physicalBlob
}

func productionChunkPolicy() chunkPolicy {
	return chunkPolicy{payloadSize: registryChunkPayloadSize, maximumBlobs: maximumPhysicalBlobCount}
}

func planLayerChunks(diskSize int64, policy chunkPolicy) ([]int64, error) {
	if diskSize < 0 || diskSize > maximumReconstructedDiskSize {
		return nil, fmt.Errorf("image layer disk size is outside the supported range")
	}
	if policy.payloadSize <= 0 || policy.payloadSize > registryChunkPayloadSize || policy.maximumBlobs <= 0 || policy.maximumBlobs > maximumPhysicalBlobCount {
		return nil, fmt.Errorf("registry chunk policy is outside the supported range")
	}
	if diskSize <= policy.payloadSize {
		return []int64{diskSize}, nil
	}
	count := diskSize / policy.payloadSize
	remainder := diskSize % policy.payloadSize
	if remainder != 0 {
		count++
	}
	if count > int64(policy.maximumBlobs) {
		return nil, fmt.Errorf("registry image requires too many physical blobs")
	}
	sizes := make([]int64, int(count))
	for index := range sizes {
		sizes[index] = policy.payloadSize
	}
	if remainder != 0 {
		sizes[len(sizes)-1] = remainder
	}
	return sizes, nil
}

func normalizeV2(manifest registryManifestV2) (normalizedRegistryManifest, error) {
	if manifest.Schema != RegistryV2ArtifactSchema {
		return normalizedRegistryManifest{}, fmt.Errorf("OCI vm image manifest does not match its config")
	}
	if err := imageartifact.ValidateLayers(manifest.Layers, manifest.TopHash); err != nil {
		return normalizedRegistryManifest{}, fmt.Errorf("validate OCI vm image manifest: %w", err)
	}
	normalized := normalizedRegistryManifest{
		topHash: manifest.TopHash, layers: manifest.Layers,
		blobCounts:    make([]int, len(manifest.Layers)),
		physicalBlobs: make([]physicalBlob, len(manifest.Layers)),
	}
	for index := range manifest.Layers {
		normalized.blobCounts[index] = 1
		normalized.physicalBlobs[index] = physicalBlob{logicalLayer: index, payloadSize: manifest.Layers[index].Disk.SizeBytes, whole: true}
	}
	return normalized, nil
}

func normalizeV3(manifest registryManifestV3) (normalizedRegistryManifest, error) {
	if manifest.Schema != ArtifactSchema || manifest.ChunkSizeBytes <= 0 || manifest.ChunkSizeBytes > registryChunkPayloadSize {
		return normalizedRegistryManifest{}, fmt.Errorf("OCI vm image manifest contains an invalid chunk policy")
	}
	layers := make([]imageartifact.Layer, len(manifest.Layers))
	for index := range manifest.Layers {
		layers[index] = manifest.Layers[index].Metadata
	}
	if err := imageartifact.ValidateLayers(layers, manifest.TopHash); err != nil {
		return normalizedRegistryManifest{}, fmt.Errorf("validate OCI vm image manifest: %w", err)
	}
	normalized := normalizedRegistryManifest{
		topHash: manifest.TopHash, chunkSize: manifest.ChunkSizeBytes, layers: layers,
		blobCounts: make([]int, len(layers)),
	}
	policy := chunkPolicy{payloadSize: manifest.ChunkSizeBytes, maximumBlobs: maximumPhysicalBlobCount}
	for logicalIndex, layer := range manifest.Layers {
		sizes, err := planLayerChunks(layer.Metadata.Disk.SizeBytes, policy)
		if err != nil {
			return normalizedRegistryManifest{}, fmt.Errorf("plan OCI vm image layer %q: %w", layer.Metadata.Hash, err)
		}
		if layer.BlobCount != len(sizes) {
			return normalizedRegistryManifest{}, fmt.Errorf("OCI vm image layer blob count does not match its disk size")
		}
		if len(normalized.physicalBlobs) > maximumPhysicalBlobCount-len(sizes) {
			return normalizedRegistryManifest{}, fmt.Errorf("registry image requires too many physical blobs")
		}
		normalized.blobCounts[logicalIndex] = len(sizes)
		for part, size := range sizes {
			normalized.physicalBlobs = append(normalized.physicalBlobs, physicalBlob{
				logicalLayer: logicalIndex, part: part, payloadSize: size, whole: len(sizes) == 1,
			})
		}
	}
	return normalized, nil
}
