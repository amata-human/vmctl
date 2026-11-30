// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

const (
	cloneSourceID = "aa000000-0000-4000-8000-000000000000"
	cloneTargetID = "bb000000-0000-4000-8000-000000000000"
)

func TestMachineServiceClonesMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := cloneSource()
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	disk := &cloneDisk{path: filepath.Join(store.Dir(), "machines", cloneTargetID, "disk.qcow2")}
	service := NewMachineService(store, disk, nil, nil)
	createdAt := time.Date(2026, time.August, 18, 19, 0, 0, 0, time.UTC)
	service.cloning.newID = func() (string, error) { return cloneTargetID, nil }
	service.cloning.now = func() time.Time { return createdAt }
	service.cloning.createConfigDrive = func(_ context.Context, machineDir, machineID string, env map[string]string) (string, error) {
		if machineDir != filepath.Join(store.Dir(), "machines", cloneTargetID) || machineID != cloneTargetID {
			t.Fatalf("config drive target = %q, %q", machineDir, machineID)
		}
		if got := env["TOKEN"]; got != "super-secret-value" {
			t.Fatalf("config drive TOKEN = %q", got)
		}
		return filepath.Join(machineDir, "config-drive.img"), nil
	}

	clone, err := service.Clone(t.Context(), CloneRequest{Source: source.Name, Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if clone.ID != cloneTargetID || clone.Name != "copy" || clone.CPUs != source.CPUs || clone.Image != source.Image || !clone.CreatedAt.Equal(createdAt) {
		t.Fatalf("clone = %#v", clone)
	}
	if clone.DiskPath != disk.path || clone.ConfigDrivePath != filepath.Join(store.Dir(), "machines", cloneTargetID, "config-drive.img") {
		t.Fatalf("clone storage = disk %q, config %q", clone.DiskPath, clone.ConfigDrivePath)
	}
	if clone.Env["TOKEN"] != source.Env["TOKEN"] || clone.State != domain.MachineStopped || clone.Runtime != nil || len(clone.Publications) != 0 || clone.ReadinessObservation != nil || clone.HealthObservation != nil {
		t.Fatalf("clone lifecycle data = %#v", clone)
	}
	if disk.calls != 1 || disk.source != source.DiskPath || disk.destination != filepath.Join(store.Dir(), "machines", cloneTargetID) {
		t.Fatalf("disk copy = calls %d, source %q, destination %q", disk.calls, disk.source, disk.destination)
	}
}

func TestMachineServiceCloneRequiresStoppedSource(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := cloneSource()
	source.State = domain.MachineRunning
	source.Runtime = &domain.Runtime{QMPPath: "/run/source.qmp"}
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, &cloneDisk{}, nil, nil)

	_, err := service.Clone(t.Context(), CloneRequest{Source: source.ID, Name: "copy"})
	if !errors.Is(err, state.ErrMachineRunning) {
		t.Fatalf("Clone() error = %v", err)
	}
	const want = "machine cannot be cloned\n  machine: source\n  current state: running\n  required state: stopped\n  hint: run 'vm stop source' first"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestMachineServiceRejectsStaleCloneBeforeStorageIO(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := cloneSource()
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	disk := &cloneDisk{}
	service := NewMachineService(store, disk, nil, nil)
	service.cloning.newID = func() (string, error) { return cloneTargetID, nil }
	change, err := service.cloning.prepare(t.Context(), CloneRequest{Source: source.ID, Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), source.ID, func(machine *domain.Machine) error {
		machine.CPUs++
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	_, err = service.cloning.execute(t.Context(), change)
	if !errors.Is(err, ErrCloneChanged) {
		t.Fatalf("clone execute error = %v", err)
	}
	const want = "machine changed during cloning\n  machine: source\n  change: source definition or lifecycle state changed\n  hint: inspect the source machine and retry cloning it"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if disk.calls != 0 {
		t.Fatalf("disk copy calls = %d, want 0", disk.calls)
	}
}

func TestMachineServiceRejectsSourceChangeDuringCloneStoragePreparation(t *testing.T) {
	base := state.MustNew(t.TempDir())
	source := cloneSource()
	if err := base.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	store := &racingCloneStore{Store: base}
	disk := &cloneDisk{path: filepath.Join(base.Dir(), "machines", cloneTargetID, "disk.qcow2")}
	service := NewMachineService(store, disk, nil, nil)
	service.cloning.newID = func() (string, error) { return cloneTargetID, nil }
	service.cloning.createConfigDrive = func(_ context.Context, machineDir, _ string, _ map[string]string) (string, error) {
		return filepath.Join(machineDir, "config-drive.img"), nil
	}
	_, err := service.Clone(t.Context(), CloneRequest{Source: source.ID, Name: "copy"})
	if !errors.Is(err, ErrCloneChanged) || !strings.Contains(err.Error(), "changed during storage preparation") {
		t.Fatalf("Clone() error = %v", err)
	}
	if disk.calls != 1 {
		t.Fatalf("disk copy calls = %d, want 1", disk.calls)
	}
	if _, resolveErr := base.Resolve(t.Context(), "copy"); resolveErr == nil {
		t.Fatal("stale clone was registered")
	}
}

func TestMachineServiceCleansPartialStorageAfterCloneDiskFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := cloneSource()
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	diskErr := errors.New("copy disk")
	disk := &cloneDisk{copy: func(_ context.Context, _, destination string) (string, error) {
		if err := os.MkdirAll(destination, 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(destination, "partial.qcow2"), []byte("partial"), 0o600); err != nil {
			return "", err
		}
		return "", diskErr
	}}
	service := NewMachineService(store, disk, nil, nil)
	service.cloning.newID = func() (string, error) { return cloneTargetID, nil }
	_, err := service.Clone(t.Context(), CloneRequest{Source: source.ID, Name: "copy"})
	if !errors.Is(err, diskErr) {
		t.Fatalf("Clone() error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(store.Dir(), "machines", cloneTargetID)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("partial clone storage remains: %v", statErr)
	}
}

func TestMachineServiceReportsCloneAndCleanupFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := cloneSource()
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	diskErr := errors.New("copy disk")
	cleanupErr := errors.New("remove partial disk")
	service := NewMachineService(store, &cloneDisk{err: diskErr}, nil, nil)
	service.cloning.newID = func() (string, error) { return cloneTargetID, nil }
	service.cloning.removeStorage = func(string) error { return cleanupErr }
	_, err := service.Clone(t.Context(), CloneRequest{Source: source.ID, Name: "copy"})
	if !errors.Is(err, diskErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("Clone() error = %v", err)
	}
	want := fmt.Sprintf("machine clone failed and cleanup was incomplete\n  machine: copy\n  failed stage: copy machine disk\n  expected path: %s\n  hint: inspect the machine storage directory before retrying", filepath.Join(store.Dir(), "machines", cloneTargetID))
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

type cloneDisk struct {
	path        string
	err         error
	copy        func(context.Context, string, string) (string, error)
	calls       int
	source      string
	destination string
}

type racingCloneStore struct {
	*state.Store
}

func (s *racingCloneStore) CloneIf(ctx context.Context, target string, clone domain.Machine, check func(domain.Machine) error) (domain.Machine, error) {
	if _, err := s.Update(ctx, target, func(source *domain.Machine) error {
		source.MemoryMiB++
		return nil
	}); err != nil {
		return domain.Machine{}, err
	}
	return s.Store.CloneIf(ctx, target, clone, check)
}

func (*cloneDisk) Clone(context.Context, domain.Image, string) (string, error) {
	return "", errors.New("unexpected image clone")
}

func (d *cloneDisk) Copy(ctx context.Context, source, destination string) (string, error) {
	d.calls++
	d.source = source
	d.destination = destination
	if d.copy != nil {
		return d.copy(ctx, source, destination)
	}
	return d.path, d.err
}

func cloneSource() domain.Machine {
	return domain.Machine{
		ID: cloneSourceID, Name: "source", Image: "ubuntu", BackingImageHash: "sha256:abc",
		DiskPath: "/machines/source/disk.qcow2", ConfigDrivePath: "/machines/source/config-drive.img",
		Arch: "x86_64", CPUs: 4, MemoryMiB: 4096, Env: map[string]string{"TOKEN": "super-secret-value"},
		VsockCID: 5000, State: domain.MachineStopped,
		Publications:         []domain.PortPublication{{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}},
		ReadinessObservation: &domain.ProbeObservation{}, HealthObservation: &domain.ProbeObservation{},
		CreatedAt: time.Date(2026, time.August, 17, 19, 0, 0, 0, time.UTC),
	}
}
