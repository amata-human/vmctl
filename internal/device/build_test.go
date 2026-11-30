// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func buildSource(t *testing.T, s Service) (string, *devicetest.Compiler) {
	t.Helper()
	return s.Packages.Compiler.(devicetest.Sources).Add(t, devicetest.Simple())
}

func TestPrepareBuildTracksSourceLikeAnImageReference(t *testing.T) {
	s, _ := testService(t)
	source, compiler := buildSource(t, s)
	saved, err := s.PrepareBuild(t.Context(), "lab", "tracked", source)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Build != source || saved.Image != "" || saved.ImageDigest == "" || filepath.Dir(saved.Library) != filepath.Join(s.Store.Dir(), "device-packages", saved.ImageDigest[len("sha256:"):]) {
		t.Fatalf("saved=%+v", saved)
	}
	unchanged, err := s.PrepareBuild(t.Context(), "lab", "tracked", source)
	if err != nil || !reflect.DeepEqual(unchanged, saved) {
		t.Fatalf("unchanged rebuild=%+v err=%v", unchanged, err)
	}
	compiler.Revision = 1
	replacement, err := s.PrepareBuild(t.Context(), "lab", "tracked", source)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.ID != saved.ID || replacement.ImageDigest == saved.ImageDigest || replacement.Library == saved.Library || !reflect.DeepEqual(replacement.Ports, saved.Ports) {
		t.Fatalf("replacement=%+v saved=%+v", replacement, saved)
	}
	if current, err := s.Resolve(t.Context(), saved.ID); err != nil || !reflect.DeepEqual(current, saved) {
		t.Fatalf("preparing a replacement changed the saved device: %+v %v", current, err)
	}
	moved, _ := buildSource(t, s)
	relocated, err := s.PrepareBuild(t.Context(), "lab", "tracked", moved)
	if err != nil || relocated.Build != moved || relocated.ImageDigest != saved.ImageDigest {
		t.Fatalf("relocated=%+v err=%v", relocated, err)
	}
}

func TestPrepareBuildRejectsChangedInterface(t *testing.T) {
	s, _ := testService(t)
	source, compiler := buildSource(t, s)
	if _, err := s.PrepareBuild(t.Context(), "lab", "tracked", source); err != nil {
		t.Fatal(err)
	}
	compiler.Descriptor.Ports = devicetest.Ports("left", "right", "server")
	_, err := s.PrepareBuild(t.Context(), "lab", "tracked", source)
	want := "device build is incompatible with its saved identity\n  device: lab/tracked\n  hint: keep the device's ports and interfaces unchanged or run 'vm stack down' before recreating the device"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v\nwant %s", err, want)
	}
}

func TestPrepareBuildKeepsMatchingLegacyArtifact(t *testing.T) {
	s, _ := testService(t)
	source, compiler := buildSource(t, s)
	built, err := s.Packages.Build(t.Context(), devicepackage.BuildRequest{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	library, err := os.ReadFile(built.LibraryPath)
	if err != nil {
		t.Fatal(err)
	}
	legacy := domain.VirtualDevice{ID: "legacy-device", Name: "lab/legacy", Stack: "lab", Build: source, Library: filepath.Join(s.Store.Dir(), "devices", "legacy-device", "device.so"), Descriptor: built.Metadata.Device}
	if err := os.MkdirAll(filepath.Dir(legacy.Library), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy.Library, library, 0600); err != nil {
		t.Fatal(err)
	}
	if err := preparePorts(&legacy); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.AddDevice(t.Context(), legacy); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Resolve(t.Context(), legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := s.PrepareBuild(t.Context(), "lab", "legacy", source)
	if err != nil || !reflect.DeepEqual(kept, saved) {
		t.Fatalf("matching legacy artifact=%+v err=%v", kept, err)
	}
	compiler.Revision = 1
	replacement, err := s.PrepareBuild(t.Context(), "lab", "legacy", source)
	if err != nil || replacement.ImageDigest == "" || replacement.Library == saved.Library {
		t.Fatalf("changed legacy source=%+v err=%v", replacement, err)
	}
}
