// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"os"
	"path/filepath"
	"testing"
)

// symlinkedDir returns a symlink in its own directory that points to a real
// directory elsewhere, as when checkpoints live on another mount.
func symlinkedDir(t *testing.T) string {
	t.Helper()
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func TestFreezePublishesUnderSymlinkedOutputParent(t *testing.T) {
	for _, protected := range []bool{false, true} {
		s, _, _ := fixture(t)
		output := filepath.Join(symlinkedDir(t), "bundle")
		var err error
		if protected {
			err = s.FreezeProtected(t.Context(), "cluster", output, "password")
		} else {
			err = s.Freeze(t.Context(), "cluster", output)
		}
		if err != nil {
			t.Fatalf("protected=%v: %v", protected, err)
		}
		if _, err := os.Stat(filepath.Join(output, "bundle.json")); err != nil {
			t.Fatalf("protected=%v: bundle not published: %v", protected, err)
		}
	}
}

func TestFreezeAcceptsSymlinkedStackManifest(t *testing.T) {
	s, output, _ := fixture(t)
	registration, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "stack.yaml")
	if err := os.Symlink(registration.Source, link); err != nil {
		t.Fatal(err)
	}
	registration.Source = link
	if err := s.Store.UpsertStackRegistration(t.Context(), registration); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", output); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	if b.StackYAML == nil {
		t.Fatal("stack YAML was not captured")
	}
}

func TestManagedCopyStillRejectsEscapingSymlink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "execution.bin")
	if err := os.Symlink(outside, source); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(t.Context(), source, filepath.Join(t.TempDir(), "copy")); err == nil {
		t.Fatal("copied a managed asset through an escaping symlink")
	}
	if err := copyOperatorFile(t.Context(), source, filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Fatalf("operator manifest copy: %v", err)
	}
}
