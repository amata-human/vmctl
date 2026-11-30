// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package imageartifact

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestLayerPartsRoundTripOneHundredChunks(t *testing.T) {
	const chunkSize = 64 << 10
	payload := make([]byte, 100*chunkSize)
	for index := range payload {
		payload[index] = byte((index*31 + 17) % 251)
	}
	image, layer := writePartTestImage(t, payload)
	var reconstructed bytes.Buffer
	for part := range 100 {
		var archive bytes.Buffer
		if err := WriteLayerPart(&archive, image, part, int64(part*chunkSize), chunkSize); err != nil {
			t.Fatalf("write part %d: %v", part, err)
		}
		var repeated bytes.Buffer
		if err := WriteLayerPart(&repeated, image, part, int64(part*chunkSize), chunkSize); err != nil {
			t.Fatalf("repeat part %d: %v", part, err)
		}
		if !bytes.Equal(archive.Bytes(), repeated.Bytes()) {
			t.Fatalf("part %d archive is not deterministic", part)
		}
		written, err := ReadLayerPart(bytes.NewReader(archive.Bytes()), layer, part, chunkSize, &reconstructed)
		if err != nil || written != chunkSize {
			t.Fatalf("read part %d = %d, %v", part, written, err)
		}
	}
	if !bytes.Equal(reconstructed.Bytes(), payload) {
		t.Fatal("reconstructed part payload differs")
	}
}

func TestLayerPartRejectsWrongOrderAndTrailingData(t *testing.T) {
	payload := []byte("part payload")
	image, layer := writePartTestImage(t, payload)
	var archive bytes.Buffer
	if err := WriteLayerPart(&archive, image, 0, 0, int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLayerPart(bytes.NewReader(archive.Bytes()), layer, 1, int64(len(payload)), &bytes.Buffer{}); err == nil {
		t.Fatal("ReadLayerPart() accepted the wrong part number")
	}
	withTrailer := append(append([]byte(nil), archive.Bytes()...), byte(1))
	if _, err := ReadLayerPart(bytes.NewReader(withTrailer), layer, 0, int64(len(payload)), &bytes.Buffer{}); err == nil {
		t.Fatal("ReadLayerPart() accepted trailing data")
	}
	if _, err := ReadLayerPart(bytes.NewReader(archive.Bytes()[:archive.Len()/2]), layer, 0, int64(len(payload)), &bytes.Buffer{}); err == nil {
		t.Fatal("ReadLayerPart() accepted a truncated archive")
	}
}

func TestLayerPartsPreserveSparseFileBytes(t *testing.T) {
	const chunkSize = int64(64 << 10)
	diskPath := filepath.Join(t.TempDir(), "sparse.qcow2")
	file, err := os.OpenFile(diskPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(chunkSize + 1); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{0x7f}, chunkSize); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatal(err)
	}
	image, layer := describePartTestImage(t, diskPath, payload)
	var reconstructed bytes.Buffer
	for part, size := range []int64{chunkSize, 1} {
		var archive bytes.Buffer
		if err := WriteLayerPart(&archive, image, part, int64(part)*chunkSize, size); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadLayerPart(bytes.NewReader(archive.Bytes()), layer, part, size, &reconstructed); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(reconstructed.Bytes(), payload) {
		t.Fatal("sparse file bytes changed during part reconstruction")
	}
}

func TestWriteLayerPartRejectsInvalidRange(t *testing.T) {
	image, _ := writePartTestImage(t, []byte("payload"))
	for _, test := range []struct {
		part         int
		offset, size int64
	}{{-1, 0, 1}, {0, -1, 1}, {0, 0, 0}, {0, 7, 1}, {0, 6, 2}} {
		if err := WriteLayerPart(&bytes.Buffer{}, image, test.part, test.offset, test.size); err == nil {
			t.Fatalf("WriteLayerPart(%d, %d, %d) accepted invalid range", test.part, test.offset, test.size)
		}
	}
}

func writePartTestImage(t *testing.T, payload []byte) (domain.Image, Layer) {
	t.Helper()
	diskPath := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	return describePartTestImage(t, diskPath, payload)
}

func describePartTestImage(t *testing.T, diskPath string, payload []byte) (domain.Image, Layer) {
	t.Helper()
	digest := sha256.Sum256(payload)
	image := domain.Image{
		DiskPath: diskPath, Format: "qcow2", Arch: "x86_64",
		VirtualSizeBytes: 1 << 30, SizeBytes: int64(len(payload)),
		ContentDigest: fmt.Sprintf("sha256:%x", digest), IdentityVersion: CPUModelIdentityVersion,
	}
	var err error
	image.Hash, err = Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := DescribeLayers([]domain.Image{image})
	if err != nil {
		t.Fatal(err)
	}
	return image, layers[0]
}
