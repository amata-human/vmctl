// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"testing"
)

type pinningBackend struct {
	backend.VM
	calls           int
	previousRuntime *domain.QEMURuntime
}

func (b *pinningBackend) PinMachine(_ context.Context, m domain.Machine) (domain.Machine, error) {
	b.calls++
	b.previousRuntime = m.QEMU
	m.QEMU = &domain.QEMURuntime{MachineType: "pc-q35-11.1", BuildID: "selected", Version: "11.1.0", Directory: "/selected"}
	m.MachineType = "pc-q35-11.1"
	return m, nil
}
func TestMachineTypeMigrationRequiresStoppedGuest(t *testing.T) {
	store := state.MustNew(t.TempDir())
	runtime := &pinningBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	if err := store.Add(t.Context(), domain.Machine{ID: "node", Name: "node", MachineType: "pc-q35-10.2", QEMU: &domain.QEMURuntime{MachineType: "pc-q35-10.2", BuildID: "old", Version: "10.2.0", Directory: "/old"}, State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	_, err := service.SetMachineType(t.Context(), "node", "q35")
	want := "machine type can only be changed while the machine is stopped\n  machine: node\n  hint: stop the machine and finish any pending power operation before changing its machine type"
	if err == nil || err.Error() != want || runtime.calls != 0 {
		t.Fatalf("running migration: %v", err)
	}
	if _, err := store.Update(t.Context(), "node", func(m *domain.Machine) error { m.State = domain.MachineStopped; return nil }); err != nil {
		t.Fatal(err)
	}
	m, err := service.SetMachineType(t.Context(), "node", "q35")
	if err != nil || m.MachineType != "pc-q35-11.1" || runtime.calls != 1 || runtime.previousRuntime != nil || m.QEMU == nil || m.QEMU.BuildID != "selected" {
		t.Fatalf("stopped migration: %#v %v", m, err)
	}
}
