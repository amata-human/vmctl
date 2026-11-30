// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type overlayDisks struct{}

func (overlayDisks) Compare(context.Context, string, string) error { return nil }

func (overlayDisks) Inspect(_ context.Context, path string) (qemuimg.Info, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return qemuimg.Info{}, err
	}
	_, backing, _ := strings.Cut(string(data), "\nbacking:")
	return qemuimg.Info{Format: "qcow2", BackingFilename: backing, FullBackingFilename: backing, VirtualSizeBytes: 1 << 30}, nil
}
func (overlayDisks) Rebase(_ context.Context, r qemuimg.RebaseRequest) error {
	data, err := os.ReadFile(r.Path)
	if err != nil {
		return err
	}
	content, _, _ := strings.Cut(string(data), "\nbacking:")
	return os.WriteFile(r.Path, []byte(content+"\nbacking:"+r.BackingPath), 0600)
}
func (overlayDisks) CreateOverlay(_ context.Context, r qemuimg.OverlayRequest) error {
	return os.WriteFile(r.Destination, []byte("delta\nbacking:"+r.BackingPath), 0600)
}
func fixtureBase(t *testing.T, store *state.Store) domain.Image {
	t.Helper()
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(disk, []byte("immutable base"), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := store.PublishImage(t.Context(), domain.Image{ID: "base", Tag: "base", DiskPath: disk, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 1 << 30, CreatedAt: time.Unix(1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	return base
}
func TestFreezeRejectsMissingBaseBeforePausing(t *testing.T) {
	s, path, r := fixture(t)
	if _, err := s.Store.Update(t.Context(), "one", func(m *domain.Machine) error { m.BackingImageHash = ""; m.BackingImageID = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err == nil {
		t.Fatal("accepted missing base")
	}
	if r.paused {
		t.Fatal("paused before base validation")
	}
}
func TestRestoreRequiresExactBaseBeforeRegistering(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	err := s.Restore(t.Context(), path)
	if err == nil || !strings.Contains(err.Error(), "base image is unavailable") {
		t.Fatalf("got %v", err)
	}
	if _, err := s.Store.StackRegistration(t.Context(), "cluster"); err == nil {
		t.Fatal("registered stack before resolving base")
	}
}
func TestRestoreRelocatesBaseAndPreservesIdentity(t *testing.T) {
	s, path, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	base := fixtureBase(t, s.Store)
	s.RestoreMachine = func(ctx context.Context, id, _, _ string) error {
		m, err := s.Store.Resolve(ctx, id)
		if err != nil {
			return err
		}
		if m.BackingImageHash != base.Hash || m.BackingImageID != base.ID || m.Image != "base" {
			return errors.New("base identity lost")
		}
		info, err := s.diskImages().Inspect(ctx, m.DiskPath)
		if err != nil {
			return err
		}
		if info.BackingFilename != base.DiskPath {
			return errors.New("backing path not relocated")
		}
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, nil }
	if err := s.Restore(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	for _, m := range b.Machines {
		if m.BaseImage != base.Hash {
			t.Fatal("missing pinned base")
		}
	}
}

type recordedOverlayDisks struct {
	overlayDisks
	rebases []qemuimg.RebaseRequest
}

func (d *recordedOverlayDisks) Rebase(ctx context.Context, r qemuimg.RebaseRequest) error {
	d.rebases = append(d.rebases, r)
	return d.overlayDisks.Rebase(ctx, r)
}

func TestRelayerComputesDeltaWithoutChangingCheckpoint(t *testing.T) {
	s, input, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", input); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce a version-1 bundle: standalone captured disks, with original
	// immutable image identities retained in each machine specification.
	b.Version = 1
	for name, m := range b.Machines {
		m.BaseImage = ""
		f := m.Files["disk.qcow2"]
		if err := os.Chmod(filepath.Join(input, f.Path), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(input, f.Path), []byte("whole disk:"+name), 0600); err != nil {
			t.Fatal(err)
		}
		f, err = describeFile(t.Context(), input, f.Path)
		if err != nil {
			t.Fatal(err)
		}
		m.Files["disk.qcow2"] = f
		b.Machines[name] = m
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	disks := &recordedOverlayDisks{}
	s.Disks = disks
	output := filepath.Join(t.TempDir(), "overlay")
	if err := s.Relayer(t.Context(), input, output); err != nil {
		t.Fatal(err)
	}
	converted, err := Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	if converted.Version != Version || !converted.CreatedAt.Equal(b.CreatedAt) {
		t.Fatal("checkpoint identity changed")
	}
	if len(disks.rebases) != 6 {
		t.Fatalf("rebases: %d", len(disks.rebases))
	}
	for i, r := range disks.rebases {
		if r.Unsafe != (i%2 == 1) {
			t.Fatal("delta computation must use safe rebase before canonicalizing")
		}
	}
	for name, m := range converted.Machines {
		if m.BaseImage != b.Machines[name].Spec.BackingImageHash {
			t.Fatal("base changed")
		}
		if m.Files["execution.bin"] != b.Machines[name].Files["execution.bin"] {
			t.Fatal("RAM changed")
		}
	}
	original, err := Read(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if original.Version != 1 {
		t.Fatal("input modified")
	}
}

func TestRestoreRejectsWrongOverlayBackingReference(t *testing.T) {
	s, _, _ := fixture(t)
	parent, err := s.Store.ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(path, []byte("disk\nbacking:/arbitrary/source/path"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.restoreOverlay(t.Context(), path, parent); err == nil {
		t.Fatal("accepted a noncanonical base reference")
	}
}

func TestFreezePinsOriginalBaseAfterTagMoves(t *testing.T) {
	s, path, _ := fixture(t)
	original, err := s.Store.ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(t.TempDir(), "replacement.qcow2")
	if err := os.WriteFile(disk, []byte("replacement base"), 0600); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.Store.PublishImage(t.Context(), domain.Image{ID: "replacement", Tag: "base", DiskPath: disk, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 1 << 30, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Freeze(t.Context(), "cluster", path); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range b.Machines {
		if m.BaseImage != original.Hash || m.BaseImage == replacement.Hash {
			t.Fatal("followed mutable tag instead of original base")
		}
	}
}
