// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestUpdateStackResourcesChangesStoppedOwnedMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped,
		CPUs: 2, MemoryMiB: 2048,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	updated, err := service.UpdateStackResources(t.Context(), machine.ID, "demo",
		StackMachineResources{CPUs: 2, MemoryMiB: 2048},
		StackMachineResources{CPUs: 8, MemoryMiB: 16384},
	)
	if err != nil {
		t.Fatal(err)
	}
	if updated.CPUs != 8 || updated.MemoryMiB != 16384 || updated.ID != machine.ID || updated.Stack != "demo" {
		t.Fatalf("updated machine = %#v", updated)
	}
	persisted, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.CPUs != 8 || persisted.MemoryMiB != 16384 {
		t.Fatalf("persisted resources = %d CPUs, %d MiB", persisted.CPUs, persisted.MemoryMiB)
	}
}

func TestUpdateStackResourcesRequiresStoppedGuest(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineRunning,
		CPUs: 2, MemoryMiB: 2048, Runtime: &domain.Runtime{QMPPath: "/qmp"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	_, err := service.UpdateStackResources(t.Context(), machine.ID, "demo",
		StackMachineResources{CPUs: 2, MemoryMiB: 2048},
		StackMachineResources{CPUs: 4, MemoryMiB: 4096},
	)
	want := "stack machine resources can only be changed while the guest is stopped\n" +
		"  machine: node\n" +
		"  current state: running\n" +
		"  hint: retry 'vm stack up' so it can reconcile the complete resource change"
	if err == nil || err.Error() != want {
		t.Fatalf("UpdateStackResources() error = %q, want %q", err, want)
	}
}

func TestUpdateStackResourcesRejectsStaleExpectedValues(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped,
		CPUs: 4, MemoryMiB: 4096,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	_, err := service.UpdateStackResources(t.Context(), machine.ID, "demo",
		StackMachineResources{CPUs: 2, MemoryMiB: 2048},
		StackMachineResources{CPUs: 8, MemoryMiB: 16384},
	)
	if !errors.Is(err, ErrMachineResourcesChanged) {
		t.Fatalf("UpdateStackResources() error = %v, want ErrMachineResourcesChanged", err)
	}
	want := "stack machine resources changed during reconciliation\n" +
		"  machine: node\n" +
		"  expected stack: demo\n" +
		"  saved stack: demo\n" +
		"  expected CPUs: 2\n" +
		"  saved CPUs: 4\n" +
		"  expected memory: 2048 MiB\n" +
		"  saved memory: 4096 MiB\n" +
		"  change: saved machine type, CPU, or memory configuration changed\n" +
		"  hint: inspect the stack and retry 'vm stack up'"
	if err.Error() != want {
		t.Fatalf("UpdateStackResources() error = %q, want %q", err, want)
	}
	persisted, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if persisted.CPUs != 4 || persisted.MemoryMiB != 4096 {
		t.Fatalf("stale update changed resources to %d CPUs, %d MiB", persisted.CPUs, persisted.MemoryMiB)
	}
}

func TestUpdateStackResourcesPersistsMachineType(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped,
		CPUs: 2, MemoryMiB: 2048,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	updated, err := service.UpdateStackResources(t.Context(), machine.ID, "demo",
		StackMachineResources{CPUs: 2, MemoryMiB: 2048},
		StackMachineResources{MachineType: "virt,virtualization=on", CPUs: 8, MemoryMiB: 16384},
	)
	if err != nil {
		t.Fatal(err)
	}
	if updated.CPUs != 8 || updated.MemoryMiB != 16384 || updated.ID != machine.ID || updated.Stack != "demo" {
		t.Fatalf("updated machine = %#v", updated)
	}
	persisted, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.MachineType != "virt,virtualization=on" || persisted.CPUs != 8 || persisted.MemoryMiB != 16384 {
		t.Fatalf("persisted resources = %d CPUs, %d MiB", persisted.CPUs, persisted.MemoryMiB)
	}
}

func TestUpdateStackResourcesTogglesHugeTLB(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "node", Name: "node", Stack: "demo", State: domain.MachineStopped, CPUs: 2, MemoryMiB: 2048, DiskPath: "/existing/disk.qcow2"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	expected := StackMachineResources{CPUs: 2, MemoryMiB: 2048}
	for _, enabled := range []bool{true, false} {
		desired := expected
		desired.HugetlbBacked = enabled
		if _, err := service.UpdateStackResources(t.Context(), machine.ID, "demo", expected, desired); err != nil {
			t.Fatal(err)
		}
		got, err := store.Resolve(t.Context(), machine.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.HugetlbBacked != enabled || got.ID != machine.ID || got.DiskPath != machine.DiskPath {
			t.Fatalf("unexpected machine: %+v", got)
		}
		expected = desired
	}
}

func TestUpdateStackResourcesTogglesMemoryMerge(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "node", Name: "node", Stack: "demo", State: domain.MachineStopped, CPUs: 2, MemoryMiB: 2048, DiskPath: "/existing/disk.qcow2"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	expected := StackMachineResources{CPUs: 2, MemoryMiB: 2048}
	for _, disabled := range []bool{true, false} {
		desired := expected
		desired.MemoryMergeDisabled = disabled
		if _, err := service.UpdateStackResources(t.Context(), machine.ID, "demo", expected, desired); err != nil {
			t.Fatal(err)
		}
		got, err := store.Resolve(t.Context(), machine.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.MemoryMergeDisabled != disabled || got.ID != machine.ID || got.DiskPath != machine.DiskPath {
			t.Fatalf("unexpected machine: %+v", got)
		}
		expected = desired
	}
}

func TestUpdateStackResourcesPersistsResolvedRuntimeAndRejectsStaleBuild(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	first := &domain.QEMURuntime{MachineType: "pc-q35-11.0", BuildID: "first", Version: "11.0.0", Directory: "/first"}
	next := &domain.QEMURuntime{MachineType: "pc-q35-11.1", BuildID: "next", Version: "11.1.0", Directory: "/next"}
	machine := domain.Machine{ID: "node", Name: "node", Stack: "demo", State: domain.MachineStopped, Arch: "x86_64", MachineType: first.MachineType, QEMU: first, CPUs: 2, MemoryMiB: 2048}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	expected := StackMachineResources{MachineType: first.MachineType, QEMU: first, CPUs: 2, MemoryMiB: 2048}
	desired := StackMachineResources{MachineType: next.MachineType, QEMU: next, CPUs: 2, MemoryMiB: 2048}
	updated, err := service.UpdateStackResources(t.Context(), machine.ID, "demo", expected, desired)
	if err != nil {
		t.Fatal(err)
	}
	if updated.MachineType != next.MachineType || updated.QEMU == nil || *updated.QEMU != *next {
		t.Fatalf("lost planned runtime: %+v", updated.QEMU)
	}
	stale := desired
	staleRuntime := *next
	staleRuntime.BuildID = "unexpected-build"
	stale.QEMU = &staleRuntime
	_, err = service.UpdateStackResources(t.Context(), machine.ID, "demo", stale, expected)
	want := "stack machine resources changed during reconciliation\n  machine: node\n  expected stack: demo\n  saved stack: demo\n  expected CPUs: 2\n  saved CPUs: 2\n  expected memory: 2048 MiB\n  saved memory: 2048 MiB\n  expected QEMU runtime: 11.1.0 (build unexpected-build, machine pc-q35-11.1, directory /next)\n  saved QEMU runtime: 11.1.0 (build next, machine pc-q35-11.1, directory /next)\n  change: saved QEMU runtime identity changed\n  hint: inspect the stack and retry 'vm stack up'"
	if !errors.Is(err, ErrMachineResourcesChanged) || err.Error() != want {
		t.Fatalf("stale runtime diagnostic: %v", err)
	}
}
