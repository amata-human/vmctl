// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

type compressedBytesLayer struct {
	v1.Layer
	data []byte
}

func (l compressedBytesLayer) Compressed() (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(l.data)), nil
}

func TestDownloadLayerRejectsMalformedZstdWithoutPanic(t *testing.T) {
	// Reproduce the two-block input described in GHSA-fpmh-frq8-7rj8.
	var input []byte
	input = append(input, 0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x38, 0x74, 0x06, 0x00, 0x42, 0xb8, 0x32, 0x0d, 0x1a, 0x00, 0x00, 0x00, 0x90, 0xaf, 0xfa, 0xff, 0x03, 0x00, 0x80, 0xff, 0x7f)
	input = append(input, bytes.Repeat([]byte{0xa5, 0x94, 0x52, 0x4a, 0x29}, 37)...)
	input = append(input, 0xa5, 0x94, 0x12, 0x00, 0xad, 0x56, 0x03, 0xee, 0xff, 0xdf, 0xb3, 0x1a, 0x1c, 0x1a, 0x00, 0xe0, 0xff, 0x1f, 0x0f, 0xb1, 0x9c, 0x5a, 0xcf, 0x4d, 0xe4, 0x1d, 0x7b, 0xab, 0x99, 0x5e, 0x01, 0x51, 0xa4, 0x73, 0xd8, 0xb1, 0xf3, 0x39, 0x4b, 0x67, 0xf6, 0xab, 0x1a, 0xab, 0x1a, 0xab, 0x1a)
	input = append(input, bytes.Repeat([]byte{0x8c, 0x31, 0xc6, 0x18, 0x63}, 1365)...)
	input = append(input, 0x8c, 0x31)
	input = append(input, bytes.Repeat([]byte{0x63, 0x8c, 0x31, 0xc6, 0x18}, 1365)...)
	input = append(input, 0x63, 0x2c)
	input = append(input, bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365)...)
	input = append(input, 0x31, 0x46)
	input = append(input, bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365)...)
	input = append(input, 0x31, 0x06, 0x00)

	digest, size, err := v1.SHA256(bytes.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "layer")
	err = downloadLayer(context.Background(), compressedBytesLayer{data: input}, v1.Descriptor{Digest: digest, Size: size}, v1.Hash{Algorithm: "sha256", Hex: "0000000000000000000000000000000000000000000000000000000000000000"}, path)
	if err == nil {
		t.Fatal("expected an error for the malformed layer or its invalid diff ID")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("incomplete layer was not removed: %v", err)
	}
}
