// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestRemovalRetainsOwnershipUntilArtifactCleanupCompletes(t *testing.T) {
	s, d := testService(t)
	// Legacy source builds kept their library here; filesystem devices keep files.
	directory := filepath.Join(s.Store.Dir(), "devices", d.ID)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "device.so"), []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(directory, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	want := "device artifact cleanup failed\n  device ID: " + d.ID + "\n  expected path: " + directory + "\n  hint: restore access to the device directory and retry 'vm stack down'"
	if err := s.RemoveStack(t.Context(), "lab"); diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != want || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("cleanup=%v; want permission error with diagnostic %s", err, want)
	}
	if _, err := s.Resolve(t.Context(), d.ID); err != nil {
		t.Errorf("lost ownership after cleanup failure: %v", err)
	}
	if err := s.Store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveStack(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry left device artifacts behind: %v", err)
	}
	// Built packages are shared cache content, independent of stack teardown.
	if _, err := os.Stat(d.Library); err != nil {
		t.Fatalf("teardown removed the cached package: %v", err)
	}
}
