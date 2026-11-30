// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
)

// BenchmarkRegistryPreparation compares the VMI bridge with direct OCI image
// preparation, including content verification and config/manifest assembly. It
// performs no network requests and uses no registry credentials. Source
// verification is excluded equally from both cases.
func BenchmarkRegistryPreparation(b *testing.B) {
	for _, fixture := range []struct {
		name string
		size int64
		step int64
	}{
		{"dense-64MiB", 64 << 20, 1 << 20},
		{"sparse-1GiB", 1 << 30, 16 << 20},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			root := b.TempDir()
			path := filepath.Join(root, "disk.raw")
			file, err := os.Create(path)
			if err != nil {
				b.Fatal(err)
			}
			random := rand.New(rand.NewPCG(2026, 918))
			payload := make([]byte, 1<<20)
			for offset := int64(0); offset < fixture.size; offset += fixture.step {
				for index := range payload {
					payload[index] = byte(random.Uint32())
				}
				if _, err := file.WriteAt(payload, offset); err != nil {
					b.Fatal(err)
				}
			}
			if err := file.Truncate(fixture.size); err != nil {
				b.Fatal(err)
			}
			if err := file.Sync(); err != nil {
				b.Fatal(err)
			}
			if err := file.Close(); err != nil {
				b.Fatal(err)
			}
			input, err := os.Open(path)
			if err != nil {
				b.Fatal(err)
			}
			hasher := sha256.New()
			if _, err := io.Copy(hasher, input); err != nil {
				b.Fatal(err)
			}
			if err := input.Close(); err != nil {
				b.Fatal(err)
			}
			image := domain.Image{DiskPath: path, Format: "raw", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048,
				Tag: "benchmark/source", Version: 1, CreatedAt: time.Unix(0, 0).UTC(),
				SizeBytes: fixture.size, VirtualSizeBytes: fixture.size, ContentDigest: fmt.Sprintf("sha256:%x", hasher.Sum(nil)),
				IdentityVersion: imageartifact.CPUModelIdentityVersion}
			image.Hash, err = imageartifact.Hash(image)
			if err != nil {
				b.Fatal(err)
			}
			for _, direct := range []bool{false, true} {
				name := "vmi-bridge"
				if direct {
					name = "direct-bundle"
				}
				b.Run(name, func(b *testing.B) {
					b.SetBytes(fixture.size)
					b.ReportAllocs()
					for b.Loop() {
						archive := filepath.Join(root, "transport.tar.gz")
						if direct {
							directory, err := os.MkdirTemp(root, "direct-")
							if err != nil {
								b.Fatal(err)
							}
							bundle := imageartifact.Bundle{Image: image, Layers: []domain.Image{image}, Source: imageartifact.Source{
								Name: image.Tag, Version: image.Version, CreatedAt: image.CreatedAt,
							}}
							prepared, err := imageFromBundle(b.Context(), bundle, directory, productionChunkPolicy())
							if err != nil {
								b.Fatal(err)
							}
							if _, err := prepared.Digest(); err != nil {
								b.Fatal(err)
							}
							b.StopTimer()
							if err := os.RemoveAll(directory); err != nil {
								b.Fatal(err)
							}
							b.StartTimer()
						} else {
							output, err := os.Create(archive)
							if err != nil {
								b.Fatal(err)
							}
							if err := imageartifact.Write(output, image); err != nil {
								b.Fatal(err)
							}
							if err := output.Sync(); err != nil {
								b.Fatal(err)
							}
							if err := output.Close(); err != nil {
								b.Fatal(err)
							}
							prepared, cleanup, err := imageFromVMI(b.Context(), archive, image.Hash, image.Arch)
							if err != nil {
								b.Fatal(err)
							}
							if _, err := prepared.Digest(); err != nil {
								b.Fatal(err)
							}
							b.StopTimer()
							if err := cleanup(); err != nil {
								b.Fatal(err)
							}
							b.StartTimer()
						}
						b.StopTimer()
						if !direct {
							if err := os.Remove(archive); err != nil {
								b.Fatal(err)
							}
						}
						b.StartTimer()
					}
				})
			}
		})
	}
}
