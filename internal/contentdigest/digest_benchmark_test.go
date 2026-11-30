// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package contentdigest

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/contextio"
)

func BenchmarkContentDigest(b *testing.B) {
	for _, fixture := range []struct {
		name       string
		size, step int64
	}{
		{"dense-256MiB", 256 << 20, 1 << 20},
		{"sparse-4GiB-256MiB-data", 4 << 30, 16 << 20},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "content")
			file, err := os.Create(path)
			if err != nil {
				b.Fatal(err)
			}
			payload := make([]byte, 1<<20)
			value := uint64(1)
			for i := range payload {
				value ^= value << 13
				value ^= value >> 7
				value ^= value << 17
				payload[i] = byte(value)
			}
			for offset := int64(0); offset < fixture.size; offset += fixture.step {
				if _, err := file.WriteAt(payload, offset); err != nil {
					b.Fatal(errors.Join(err, file.Close()))
				}
			}
			if err := file.Truncate(fixture.size); err != nil {
				b.Fatal(errors.Join(err, file.Close()))
			}
			if err := file.Close(); err != nil {
				b.Fatal(err)
			}
			for _, algorithm := range []string{SHA256, Nonzero} {
				b.Run(algorithm+"/file", func(b *testing.B) {
					b.SetBytes(fixture.size)
					b.ReportAllocs()
					for b.Loop() {
						if _, _, err := File(b.Context(), path, algorithm); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
			b.Run(Nonzero+"/stream", func(b *testing.B) {
				file, err := os.Open(path)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					if err := file.Close(); err != nil {
						b.Error(err)
					}
				})
				b.SetBytes(fixture.size)
				b.ReportAllocs()
				for b.Loop() {
					writer, err := New(Nonzero, fixture.size)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := contextio.Copy(b.Context(), writer, io.NewSectionReader(file, 0, fixture.size)); err != nil {
						b.Fatal(err)
					}
					if _, err := writer.Sum(); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
