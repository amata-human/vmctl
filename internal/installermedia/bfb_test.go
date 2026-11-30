// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pierrec/lz4/v4"
)

func TestBFBDiskPayloadIsTarLZ4(t *testing.T) {
	bundle, raw := testBFB(t)
	archive := tar.NewReader(bytes.NewReader(bundle))
	for _, name := range []string{"manifest.json", "software-inventory.json", "disk.tar.lz4"} {
		header, err := archive.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != name {
			t.Fatalf("BFB entry = %q, want %q", header.Name, name)
		}
		if name != "disk.tar.lz4" {
			continue
		}
		if header.Size >= int64(len(raw))/4 {
			t.Fatalf("compressible disk payload was not reduced: %d bytes", header.Size)
		}
		compressed := lz4.NewReader(archive)
		disk := tar.NewReader(compressed)
		header, err = disk.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != "disk.raw" || header.Size != int64(len(raw)) {
			t.Fatalf("unexpected compressed disk header: %+v", header)
		}
		got, err := io.ReadAll(disk)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatal("compressed payload changed the raw disk")
		}
	}
}

func testBFB(t *testing.T) ([]byte, []byte) {
	t.Helper()
	directory := t.TempDir()
	raw := bytes.Repeat([]byte{0x5a}, 4096)
	for name, content := range map[string][]byte{"disk.raw": raw, "inventory.json": []byte(`{"Members":[]}`)} {
		if err := os.WriteFile(filepath.Join(directory, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(directory, "os.bfb")
	if err := CreateBFB(filepath.Join(directory, "disk.raw"), filepath.Join(directory, "inventory.json"), output); err != nil {
		t.Fatal(err)
	}
	bundle, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return bundle, raw
}

func TestBFBRawDiskRoundTrip(t *testing.T) {
	bundle, raw := testBFB(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, make([]byte, len(raw)), 0o600); err != nil {
		t.Fatal(err)
	}
	progress := 0
	if err := WriteBFB(context.Background(), bytes.NewReader(bundle), target, func() { progress++ }); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, got) || progress != 2 {
		t.Fatalf("raw disk differs or verification did not run: progress=%d", progress)
	}
}

func TestBFBRejectsInvalidOrIncompleteRawDisk(t *testing.T) {
	bundle, raw := testBFB(t)
	legacy := legacyGzipBFB(t, bundle, raw)
	corrupt := mutateBFBDisk(t, bundle, func(payload []byte) []byte {
		changed := bytes.Clone(raw)
		changed[0] ^= 1
		var output bytes.Buffer
		if err := writeDiskArchive(&output, bytes.NewReader(changed), int64(len(changed))); err != nil {
			t.Fatal(err)
		}
		return output.Bytes()
	})
	for name, input := range map[string][]byte{
		"qcow is not a raw bundle": []byte("QFI\xfb"),
		"corrupt disk":             corrupt,
		"codec version mismatch":   bytes.Replace(bundle, []byte(`"version":3`), []byte(`"version":2`), 1),
		"truncated legacy gzip trailer": mutateBFBDisk(t, legacy, func(payload []byte) []byte {
			return payload[:len(payload)-1]
		}),
		"extra legacy gzip member": mutateBFBDisk(t, legacy, func(payload []byte) []byte {
			return append(payload, payload...)
		}),
		"truncated compressed disk": mutateBFBDisk(t, bundle, func(payload []byte) []byte {
			return payload[:len(payload)/2]
		}),
		"truncated lz4 trailer": mutateBFBDisk(t, bundle, func(payload []byte) []byte {
			return payload[:len(payload)-1]
		}),
		"corrupt lz4 checksum": mutateBFBDisk(t, bundle, func(payload []byte) []byte {
			payload[len(payload)-1] ^= 1
			return payload
		}),
		"extra lz4 frame": mutateBFBDisk(t, bundle, func(payload []byte) []byte {
			return append(payload, payload...)
		}),
		"trailing bytes": mutateBFBDisk(t, bundle, func(payload []byte) []byte {
			return append(payload, []byte("unexpected")...)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, make([]byte, len(raw)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteBFB(context.Background(), bytes.NewReader(input), target, func() {}); err == nil {
				t.Fatal("invalid image accepted")
			}
		})
	}
}

func TestBFBReportsGzipChecksumFailure(t *testing.T) {
	bundle, raw := testBFB(t)
	bundle = legacyGzipBFB(t, bundle, raw)
	corrupt := mutateBFBDisk(t, bundle, func(payload []byte) []byte {
		payload[len(payload)-8] ^= 1
		return payload
	})
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, make([]byte, len(raw)), 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteBFB(context.Background(), bytes.NewReader(corrupt), target, func() {})
	want := "DPU BFB compressed disk cannot be completed\n  system error: gzip: invalid checksum"
	if err == nil || err.Error() != want || !errors.Is(err, gzip.ErrChecksum) {
		t.Fatalf("got %v, want %q with wrapped gzip checksum error", err, want)
	}
}

func mutateBFBDisk(t *testing.T, bundle []byte, mutate func([]byte) []byte) []byte {
	t.Helper()
	input := tar.NewReader(bytes.NewReader(bundle))
	var buffer bytes.Buffer
	output := tar.NewWriter(&buffer)
	for {
		header, err := input.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(input)
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "disk.tar.gz" || header.Name == "disk.tar.lz4" {
			data = mutate(data)
		}
		header.Size = int64(len(data))
		if err := output.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := output.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestBFBLegacyGzipRoundTrip(t *testing.T) {
	bundle, raw := testBFB(t)
	bundle = legacyGzipBFB(t, bundle, raw)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, make([]byte, len(raw)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteBFB(context.Background(), bytes.NewReader(bundle), target, func() {}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, got) {
		t.Fatal("legacy gzip payload changed")
	}
}

func TestBFBReportsLZ4ChecksumFailure(t *testing.T) {
	bundle, raw := testBFB(t)
	var expected, received uint32
	corrupt := mutateBFBDisk(t, bundle, func(payload []byte) []byte {
		expected = binary.LittleEndian.Uint32(payload[len(payload)-4:])
		payload[len(payload)-1] ^= 1
		received = binary.LittleEndian.Uint32(payload[len(payload)-4:])
		return payload
	})
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, make([]byte, len(raw)), 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteBFB(context.Background(), bytes.NewReader(corrupt), target, func() {})
	want := fmt.Sprintf("DPU BFB compressed disk cannot be completed\n  system error: %s: got %x; expected %x", lz4.ErrInvalidFrameChecksum, expected, received)
	if err == nil || err.Error() != want || !errors.Is(err, lz4.ErrInvalidFrameChecksum) {
		t.Fatalf("got %v, want %q with wrapped lz4 checksum error", err, want)
	}
}

func legacyGzipBFB(t *testing.T, bundle, raw []byte) []byte {
	t.Helper()
	var disk bytes.Buffer
	compressed := gzip.NewWriter(&disk)
	inner := tar.NewWriter(compressed)
	if err := inner.WriteHeader(&tar.Header{Name: "disk.raw", Mode: 0o644, Size: int64(len(raw))}); err != nil {
		t.Fatal(err)
	}
	if _, err := inner.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := inner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	input := tar.NewReader(bytes.NewReader(bundle))
	var result bytes.Buffer
	output := tar.NewWriter(&result)
	for {
		header, err := input.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(input)
		if err != nil {
			t.Fatal(err)
		}
		switch header.Name {
		case "manifest.json":
			var manifest diskManifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			manifest.Version = 2
			data, err = json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
		case "disk.tar.lz4":
			header.Name, data = "disk.tar.gz", disk.Bytes()
		}
		header.Size = int64(len(data))
		if err := output.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := output.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func TestBFBRejectsOversizedImageBeforeWriting(t *testing.T) {
	bundle, _ := testBFB(t)
	target := filepath.Join(t.TempDir(), "target")
	original := bytes.Repeat([]byte{0x12}, 512)
	if err := os.WriteFile(target, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteBFB(context.Background(), bytes.NewReader(bundle), target, func() {}); err == nil {
		t.Fatal("oversized image accepted")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatal("oversized image changed target")
	}
}

func TestBFBCancellation(t *testing.T) {
	bundle, raw := testBFB(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, make([]byte, len(raw)), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WriteBFB(ctx, bytes.NewReader(bundle), target, func() {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}
