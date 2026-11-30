// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestCompletionTracksOperationNotOSVersion(t *testing.T) {
	root := t.TempDir()
	efi, disk := filepath.Join(root, "installer.efi"), filepath.Join(root, "disk.img")
	if err := os.WriteFile(efi, fixtureEFI(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CreateTemplate(efi, disk); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	if done, err := Installed(disk, id); err != nil || done {
		t.Fatalf("before installation: %t, %v", done, err)
	}
	if err := MarkInstalled(disk, id); err != nil {
		t.Fatal(err)
	}
	if done, err := Installed(disk, id); err != nil || !done {
		t.Fatalf("completed operation: %t, %v", done, err)
	}
	if done, err := Installed(disk, strings.Repeat("b", 32)); err != nil || done {
		t.Fatalf("different operation: %t, %v", done, err)
	}
	if err := MarkInstalled(disk, ""); err == nil {
		t.Fatal("accepted missing operation ID")
	}
}

func TestCompletionRejectsInterruptedDirectory(t *testing.T) {
	root := t.TempDir()
	efi, disk := filepath.Join(root, "installer.efi"), filepath.Join(root, "disk.img")
	if err := os.WriteFile(efi, fixtureEFI(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CreateTemplate(efi, disk); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	if err := MarkInstalled(disk, id); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}
	entry := bytes.Index(raw, []byte("NICO       "))
	if entry < 0 {
		t.Fatal("fixture marker directory not found")
	}
	// Model the retained DPU's invalid FAT directory start cluster.
	raw[entry+20], raw[entry+21] = 0xff, 0xff
	raw[entry+26], raw[entry+27] = 0xff, 0xff
	if err := os.WriteFile(disk, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	done, err := Installed(disk, id)
	if done || !errors.Is(err, ErrIncompleteInstallation) || !strings.Contains(err.Error(), "invalid start cluster") {
		t.Fatalf("interrupted directory: done=%t error=%v", done, err)
	}
}

func TestCompletionDoesNotReclassifyDiskIOErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.img")
	if _, err := Installed(path, strings.Repeat("a", 32)); !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrIncompleteInstallation) {
		t.Fatalf("disk open error reclassified as interrupted installation: %v", err)
	}
	for _, cause := range []error{syscall.EIO, &os.PathError{Op: "read", Path: path, Err: syscall.EIO}} {
		err := incompleteInstallation(failure("installed disk read failed", cause))
		if !errors.Is(err, cause) || errors.Is(err, ErrIncompleteInstallation) {
			t.Fatalf("disk I/O error reclassified as interrupted installation: %v", err)
		}
	}
}
