// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func deviceDirectory(t *testing.T, s Service, d domain.VirtualDevice) string {
	t.Helper()
	directory, err := devicefs.Path(s.Store.Dir(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestFilesystemFollowsLogicalIdentityAndExplicitRemoval(t *testing.T) {
	s, stateless := testService(t)
	if _, err := os.Stat(deviceDirectory(t, s, stateless)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stateless storage: %v", err)
	}
	descriptor := stateless.Descriptor
	descriptor.Filesystem = true
	source, _ := s.Packages.Compiler.(devicetest.Sources).Add(t, descriptor)
	first, err := s.PrepareBuild(t.Context(), "lab", "persistent", source)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.PrepareBuild(t.Context(), "lab", "other", source)
	if err != nil {
		t.Fatal(err)
	}
	directory := deviceDirectory(t, s, first)
	owner, err := devicefs.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	files, err := owner.FS()
	if err != nil {
		t.Fatal(err)
	}
	f, err := files.OpenFile("state", os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("saved")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Sync(), f.Close(), files.Sync("."), owner.Close()); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{ID: "old-dpu", Name: "old-dpu", Stack: "lab", State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "device", DeviceID: first.ID, Source: first.Name, Port: "left", Library: first.Library, Descriptor: first.Descriptor}}}
	if err := s.Store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Remove(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	again, err := s.PrepareBuild(t.Context(), "lab", "persistent", source)
	if err != nil || again.ID != first.ID {
		t.Fatalf("identity changed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(directory, "state")); err != nil || string(data) != "saved" {
		t.Fatalf("state lost: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(deviceDirectory(t, s, second), "state")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("identities shared files: %v", err)
	}
	if err := s.Remove(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("storage remains: %v", err)
	}
	if _, err := os.Stat(deviceDirectory(t, s, second)); err != nil {
		t.Fatalf("unrelated storage removed: %v", err)
	}
	if err := os.RemoveAll(deviceDirectory(t, s, second)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareBuild(t.Context(), "lab", "other", source); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing established storage reset: %v", err)
	}
}

func TestFilesystemIsIndependentOfSharedImagePackage(t *testing.T) {
	s, ref, stop := imageService(t, true)
	first, err := s.EnsureImage(t.Context(), "one", "device", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.EnsureImage(t.Context(), "two", "device", ref.Name())
	if err != nil {
		t.Fatal(err)
	}
	if first.Library != second.Library || deviceDirectory(t, s, first) == deviceDirectory(t, s, second) {
		t.Fatal("storage follows library instead of identity")
	}
	stop()
	s.Packages.Registry = nil
	if _, err := s.EnsureImage(t.Context(), "one", "device", ref.Name()); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(second.Library); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(deviceDirectory(t, s, second)); err != nil {
		t.Fatal(err)
	}
}
