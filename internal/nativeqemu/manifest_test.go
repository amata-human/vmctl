// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package nativeqemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runtimeFixture(t *testing.T, root, id, version string) string {
	t.Helper()
	directory := filepath.Join(root, id)
	if err := os.MkdirAll(filepath.Join(directory, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64"} {
		if err := os.WriteFile(filepath.Join(directory, "bin", name), []byte("not executed"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteManifest(t.Context(), directory, id, version); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestValidateCompleteRuntimeInventory(t *testing.T) {
	for _, change := range []string{"added", "removed", "changed", "permissions", "symlink", "manifest-link", "identity"} {
		t.Run(change, func(t *testing.T) {
			id := strings.Repeat("a", 64)
			dir := runtimeFixture(t, t.TempDir(), id, "11.1.0")
			if _, err := ValidateDirectory(t.Context(), dir, id); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(dir, "bin", "qemu-system-x86_64")
			var err error
			switch change {
			case "added":
				err = os.WriteFile(filepath.Join(dir, "unexpected"), []byte("data"), 0600)
			case "removed":
				err = os.Remove(binary)
			case "changed":
				err = os.WriteFile(binary, []byte("changed"), 0755)
			case "permissions":
				err = os.Chmod(binary, 0644)
			case "symlink":
				err = os.Symlink("/etc/passwd", filepath.Join(dir, "outside"))
			case "manifest-link":
				original := filepath.Join(dir, ManifestName)
				outside := filepath.Join(t.TempDir(), ManifestName)
				if err := os.Rename(original, outside); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(outside, original)
			case "identity":
				id = strings.Repeat("b", 64)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ValidateDirectory(t.Context(), dir, id); err == nil {
				t.Fatal("accepted changed runtime")
			}
		})
	}
}

func TestFindRuntimeUsesExactBuildAndRejectsAmbiguousVersion(t *testing.T) {
	root := t.TempDir()
	a := strings.Repeat("a", 64)
	b := strings.Repeat("b", 64)
	first := runtimeFixture(t, root, a, "10.2.4")
	runtimeFixture(t, root, b, "11.1.0")
	path, m, err := Find(t.Context(), root, a, "10.2.4")
	if err != nil || path != first || m.BuildID != a {
		t.Fatalf("selection %q %#v: %v", path, m, err)
	}
	if _, _, err := Find(t.Context(), root, a, "11.1.0"); err == nil {
		t.Fatal("accepted wrong version")
	}
	if _, _, err := Find(t.Context(), root, "", "12.0.0"); err == nil || !strings.Contains(err.Error(), "12.0.0") {
		t.Fatalf("missing version: %v", err)
	}
	runtimeFixture(t, root, strings.Repeat("c", 64), "11.1.0")
	if _, _, err := Find(t.Context(), root, "", "11.1.0"); err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous version: %v", err)
	}
}

func TestBuildOnlyLeavesActiveRuntimeUnchanged(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("old", filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	b := &fakeBuilder{}
	if err := (Installer{Root: root, Builder: b, NoActivate: true}).Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	active, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || active != "old" {
		t.Fatalf("active %q: %v", active, err)
	}
}

func TestManifestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := WriteManifest(ctx, t.TempDir(), strings.Repeat("a", 64), "11.1.0")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestVersionLookupRequiresMatchingRegistryIdentity(t *testing.T) {
	root := t.TempDir()
	id := strings.Repeat("a", 64)
	dir := runtimeFixture(t, root, id, "11.1.0")
	if err := WriteManifest(t.Context(), dir, strings.Repeat("b", 64), "11.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Find(t.Context(), root, "", "11.1.0"); err == nil {
		t.Fatal("selected runtime registered under a different identity")
	}
}
