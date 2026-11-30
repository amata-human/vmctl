// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package imageartifact

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestNonzeroBundlePreservesMixedIdentityChain(t *testing.T) {
	for _, parentVersion := range []int{LegacyIdentityVersion, LayeredIdentityVersion, CPUModelIdentityVersion, IdentityVersion} {
		t.Run(fmt.Sprint(parentVersion), func(t *testing.T) {
			var chain []domain.Image
			var contents [][]byte
			for index, version := range []int{parentVersion, IdentityVersion} {
				payload := make([]byte, 3*contentdigest.BlockSize+13)
				copy(payload[index*contentdigest.BlockSize+4093:], "image-content")
				algorithm, err := ContentAlgorithm(version)
				if err != nil {
					t.Fatal(err)
				}
				digest, err := contentdigest.Bytes(algorithm, payload)
				if err != nil {
					t.Fatal(err)
				}
				image := domain.Image{
					Tag: "mixed", Version: 1, CreatedAt: time.Unix(1, 0).UTC(),
					DiskPath: filepath.Join(t.TempDir(), "disk.qcow2"), Format: "qcow2", Arch: "x86_64",
					SizeBytes: int64(len(payload)), ContentDigest: digest, IdentityVersion: version,
				}
				if version >= LayeredIdentityVersion {
					image.VirtualSizeBytes = 1 << 30
				}
				if index > 0 {
					image.ParentHash = chain[index-1].Hash
				}
				image.Hash, err = Hash(image)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(image.DiskPath, payload, 0o600); err != nil {
					t.Fatal(err)
				}
				chain = append(chain, image)
				contents = append(contents, payload)
			}
			var archive bytes.Buffer
			if err := Write(&archive, chain[1], chain); err != nil {
				t.Fatal(err)
			}
			got, err := ReadBundle(&archive, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for index, image := range got.Layers {
				if image.Hash != chain[index].Hash || image.ContentDigest != chain[index].ContentDigest || image.IdentityVersion != chain[index].IdentityVersion {
					t.Fatalf("layer %d changed identity: %#v", index, image)
				}
				payload, err := os.ReadFile(image.DiskPath)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(payload, contents[index]) {
					t.Fatalf("layer %d changed bytes", index)
				}
			}
		})
	}
}

func TestLayerRejectsDigestAlgorithmForDifferentIdentityVersion(t *testing.T) {
	for _, version := range []int{LegacyIdentityVersion, LayeredIdentityVersion, CPUModelIdentityVersion, IdentityVersion} {
		algorithm, err := ContentAlgorithm(version)
		if err != nil {
			t.Fatal(err)
		}
		wrong := contentdigest.Nonzero
		if version == IdentityVersion {
			wrong = contentdigest.SHA256
		}
		image := domain.Image{IdentityVersion: version, Format: "raw", Arch: "x86_64", ContentDigest: wrong + ":" + strings.Repeat("0", 64)}
		image.Hash, err = Hash(image)
		if err != nil {
			t.Fatal(err)
		}
		_, err = DescribeLayers([]domain.Image{image})
		want := fmt.Sprintf("image identity version %d requires %s content digests", version, algorithm)
		if err == nil || err.Error() != want {
			t.Fatalf("version %d: %v; want %s", version, err, want)
		}
	}
}

func TestLegacyImageIdentityKnownHashes(t *testing.T) {
	// Calculated independently from the ordered JSON encoding using hashlib.
	for index, want := range []string{
		"9164c56f522913f358443fdf81ad386a99814369d818a98671700a183dbeb975",
		"77f27d0911c623c1814abe433cf79c83ddf3c83115fe5ba8df4ffc8770bca556",
		"a2f9b108ca89fba53d3fab9b4472a5f2113f89c51d4b3d4e9fe4fc10ccbcefd7",
	} {
		version := index + 2
		image := domain.Image{IdentityVersion: version, ContentDigest: "sha256:" + strings.Repeat("a", 64),
			Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048, SSHUser: "vm"}
		if version >= 3 {
			image.VirtualSizeBytes = 1 << 30
		}
		if version == 4 {
			image.CPUModel = "max"
		}
		got, err := Hash(image)
		if err != nil || got != "sha256:"+want {
			t.Fatalf("v%d hash = %s, %v; want %s", version, got, err, want)
		}
	}
}
