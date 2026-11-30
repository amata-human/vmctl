// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"os"
	"strconv"
	"testing"

	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestRegistryNonzeroDigestAcrossUnalignedParts(t *testing.T) {
	for _, chunkSize := range []int64{40 << 10, registryChunkPayloadSize} {
		t.Run(strconv.FormatInt(chunkSize, 10), func(t *testing.T) {
			_, chain := writeMixedVMI(t, []int64{8 << 10, 3*contentdigest.BlockSize + 13})
			top := &chain[1]
			payload := make([]byte, top.SizeBytes)
			copy(payload[contentdigest.BlockSize-3:], "cross-block-boundary")
			if err := os.WriteFile(top.DiskPath, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			top.IdentityVersion = imageartifact.IdentityVersion
			top.ContentDigest, err = contentdigest.Bytes(contentdigest.Nonzero, payload)
			if err != nil {
				t.Fatal(err)
			}
			top.Hash, err = imageartifact.Hash(*top)
			if err != nil {
				t.Fatal(err)
			}
			bundle := imageartifact.Bundle{Image: *top, Layers: chain, Source: imageartifact.Source{Name: top.Tag, Version: top.Version, CreatedAt: top.CreatedAt}}
			prepared, err := imageFromBundle(t.Context(), bundle, t.TempDir(), chunkPolicy{payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount})
			if err != nil {
				t.Fatal(err)
			}
			reference, err := ParseReference(newTestRegistry(t)+"/team/nonzero:v5", true)
			if err != nil {
				t.Fatal(err)
			}
			if err := remote.Write(reference, prepared); err != nil {
				t.Fatal(err)
			}
			pulled, _, err := (Service{}).PullBundle(t.Context(), reference, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(pulled.Image.DiskPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, payload) || pulled.Image.Hash != top.Hash || pulled.Layers[0].Hash != chain[0].Hash {
				t.Fatal("mixed v4/v5 registry transfer changed content or identity")
			}
			// Move data to a different block without changing file length.
			mutated := make([]byte, len(payload))
			copy(mutated[2*contentdigest.BlockSize-3:], "cross-block-boundary")
			if err := os.WriteFile(top.DiskPath, mutated, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := imageFromBundle(t.Context(), bundle, t.TempDir(), chunkPolicy{payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount}); err == nil {
				t.Fatal("relocated nonzero block passed verification")
			}
		})
	}
}
