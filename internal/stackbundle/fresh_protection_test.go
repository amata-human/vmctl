// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFreshProtectedCaptureRoundTrip(t *testing.T) {
	s, output, _ := fixture(t)
	if err := s.FreezeProtected(t.Context(), "cluster", output, "test password"); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "plain")
	if err := Unprotect(t.Context(), output, plain, "test password"); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), plain)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Machines) != 3 {
		t.Fatalf("machines: %d", len(b.Machines))
	}
	for name, m := range b.Machines {
		for _, asset := range []string{"disk.qcow2", "execution.bin"} {
			file := m.Files[asset]
			if err := validateFileDescriptor(file); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(plain, file.Path))
			if err != nil {
				t.Fatal(err)
			}
			if asset == "execution.bin" && string(data) != "ram:"+name {
				t.Fatalf("incorrect memory for %s", name)
			}
		}
	}
}

func TestFreshCaptureDefersOnlyLargeChecksums(t *testing.T) {
	s, path, _ := fixture(t)
	s.captured = &capturedBundle{}
	if err := s.freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(s.captured.directory); err != nil {
			t.Error(err)
		}
	}()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published unfinished bundle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.captured.directory, "bundle.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published unfinished manifest: %v", err)
	}
	if s.captured.bundle.StackYAML.SHA256 == "" {
		t.Fatal("lost YAML integrity check")
	}
	for _, m := range s.captured.bundle.Machines {
		for _, asset := range []string{"disk.qcow2", "execution.bin"} {
			f := m.Files[asset]
			if f.SHA256 != "" || f.Size == 0 {
				t.Fatalf("checksum was not deferred: %+v", f)
			}
		}
	}
}

func TestArchiveFreshDigestRejectsChangedSizeAndCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "asset"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, size := range []int64{3, 5} {
		archive := tar.NewWriter(io.Discard)
		if _, err := archiveFileDigest(t.Context(), root, archive, File{Path: "asset", Size: size}, true); err == nil {
			t.Fatal("accepted changed size")
		}
		// The incomplete archive is intentionally discarded.
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var data bytes.Buffer
	archive := tar.NewWriter(&data)
	f, err := archiveFileDigest(t.Context(), root, archive, File{Path: "asset", Size: 4}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateFileDescriptor(f); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	archive = tar.NewWriter(io.Discard)
	if _, err := archiveFileDigest(ctx, root, archive, File{Path: "asset", Size: 4}, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	// Cancellation leaves a partial tar member, which must not be published.
}

func TestFreshProtectedCaptureFailureDoesNotPublish(t *testing.T) {
	s, output, runtime := fixture(t)
	runtime.fail = true
	if err := s.FreezeProtected(t.Context(), "cluster", output, "test password"); err == nil {
		t.Fatal("capture succeeded")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published failed capture: %v", err)
	}
}
