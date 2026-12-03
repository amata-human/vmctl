// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"slices"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestMachineRegistrationOwnsDefaultBootOrder(t *testing.T) {
	spec := machinespec.ResolvedMachineSpec{BoardType: domain.BlueFieldBMCBoard, MemoryMergeDisabled: true, BootOrder: []string{domain.BootNetwork, domain.BootDisk}}
	machine := machineFromResolvedSpec(spec, time.Time{})
	spec.BootOrder[0] = domain.BootDisk
	if machine.BootOrder[0] != domain.BootNetwork || machine.BootSetting != nil || machine.BoardType != domain.BlueFieldBMCBoard || !machine.MemoryMergeDisabled {
		t.Fatalf("registration=%+v", machine)
	}
}

func TestStackRuntimeSavesBootOrderWithoutPowerOperations(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/qmp", BootID: "current"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := lifecycle.NewMachineService(store, nil, nil, nil)
	runtime := NewStackRuntime(StackRuntimeConfig{UpdateMachineBootOrder: service.UpdateStackBootOrder})
	desired := []string{domain.BootNetwork, domain.BootDisk}
	updated, err := runtime.UpdateMachineBootOrder(t.Context(), machine.ID, "demo", nil, desired)
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != domain.MachineRunning || updated.Runtime.BootID != "current" || !slices.Equal(updated.BootOrder, desired) {
		t.Fatalf("updated=%+v", updated)
	}
}
