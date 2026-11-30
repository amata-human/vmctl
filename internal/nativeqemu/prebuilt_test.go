// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package nativeqemu

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestActivationRetainsOldRuntimeAndRejectsFailedVerification(t *testing.T) {
	root := t.TempDir()
	id := strings.Repeat("a", 64)
	directory := runtimeFixture(t, t.TempDir(), id, "11.1.0")
	if err := os.Symlink("old", filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("wrong binary version")
	if _, err := activate(t.Context(), root, directory, id, func(context.Context, string, Manifest) error { return cause }); !errors.Is(err, cause) {
		t.Fatalf("lost cause: %v", err)
	}
	current, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || current != "old" {
		t.Fatalf("failed activation changed default: %q %v", current, err)
	}
	if _, err := activate(t.Context(), root, directory, id, func(context.Context, string, Manifest) error { return nil }); err != nil {
		t.Fatal(err)
	}
	actual, err := filepath.EvalSymlinks(filepath.Join(root, "current"))
	if err != nil || actual != directory {
		t.Fatalf("activation: %q %v", actual, err)
	}
	if _, err := ValidateDirectory(t.Context(), filepath.Join(root, id), id); err != nil {
		t.Fatal(err)
	}
}

func TestPrebuiltChecksumFailureDoesNotActivate(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(t.TempDir(), "runtime.tar.gz")
	if err := os.WriteFile(archive, []byte("invalid archive"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := InstallArchive(t.Context(), root, "file://"+archive, strings.Repeat("a", 64), "")
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("error: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "current")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("activated invalid archive: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("download cleanup: %v %v", entries, err)
	}
}

func TestArchiveRejectsEscapingPathsAndLinks(t *testing.T) {
	for _, header := range []*tar.Header{
		{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0600},
		{Name: "/absolute", Typeflag: tar.TypeReg, Mode: 0600},
		{Name: "outside", Typeflag: tar.TypeSymlink, Linkname: "../escape"},
		{Name: "outside", Typeflag: tar.TypeLink, Linkname: "../escape"},
	} {
		t.Run(header.Name+header.Linkname, func(t *testing.T) {
			archive := filepath.Join(t.TempDir(), "runtime.tar.gz")
			file, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			gz := gzip.NewWriter(file)
			tw := tar.NewWriter(gz)
			if err := errors.Join(tw.WriteHeader(header), tw.Close(), gz.Close(), file.Close()); err != nil {
				t.Fatal(err)
			}
			if err := extractArchive(t.Context(), archive, t.TempDir()); err == nil {
				t.Fatal("accepted escaping archive entry")
			}
		})
	}
}

func TestPrebuiltCannotSilentlyReuseDifferentContents(t *testing.T) {
	id := strings.Repeat("a", 64)
	root := t.TempDir()
	runtimeFixture(t, root, id, "11.1.0")
	source := runtimeFixture(t, t.TempDir(), id, "11.1.0")
	if err := os.WriteFile(filepath.Join(source, "bin", "qemu-system-x86_64"), []byte("different build"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := WriteManifest(t.Context(), source, id, "11.1.0"); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "runtime.tar.gz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	for _, name := range []string{ManifestName, "bin/qemu-system-x86_64", "bin/qemu-system-aarch64"} {
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	_, err = InstallArchive(t.Context(), root, "file://"+archivePath, hex.EncodeToString(digest[:]), id)
	want := "QEMU build ID is already installed with different contents\n  build ID: " + id + "\n  installed directory: " + filepath.Join(root, id) + "\n  hint: use an artifact with a distinct build ID; the existing runtime has been retained"
	if err == nil || err.Error() != want {
		t.Fatalf("conflicting artifact: %v", err)
	}
}

func TestArchiveRejectsOversizedEntryBeforeExtraction(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "runtime.tar.gz")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "oversized", Typeflag: tar.TypeReg, Mode: 0755, Size: (8 << 30) + 1}); err != nil {
		t.Fatal(err)
	}
	// Deliberately omit the body: the size must be rejected before any read or write.
	if err := errors.Join(gz.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	destination := t.TempDir()
	err = extractArchive(t.Context(), archive, destination)
	if err == nil || err.Error() != "QEMU archive exceeds the 8 GiB extraction limit" {
		t.Fatalf("oversized entry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "oversized")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized file created: %v", err)
	}
}
