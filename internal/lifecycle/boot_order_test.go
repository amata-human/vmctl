// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestUpdateStackBootOrderRejectsStaleOrForeignPolicy(t *testing.T) {
	for _, test := range []struct {
		name, stack string
		expected    []string
	}{
		{name: "stale policy", stack: "demo", expected: nil},
		{name: "foreign stack", stack: "other", expected: []string{domain.BootDisk, domain.BootNetwork}},
		{name: "missing stack", expected: []string{domain.BootDisk, domain.BootNetwork}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			machine := domain.Machine{ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineRunning, BootOrder: []string{domain.BootDisk, domain.BootNetwork}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			machine, resolveErr := store.Resolve(t.Context(), machine.ID)
			if resolveErr != nil {
				t.Fatal(resolveErr)
			}
			service := NewMachineService(store, nil, nil, nil)
			_, err := service.UpdateStackBootOrder(t.Context(), machine.ID, test.stack, test.expected, []string{domain.BootNetwork, domain.BootDisk})
			if !errors.Is(err, ErrMachineBootOrderChanged) {
				t.Fatalf("error=%v, want stale policy conflict", err)
			}
			want := "stack machine boot order changed during reconciliation\n  machine: node"
			if test.stack != "" {
				want += "\n  expected stack: " + test.stack
			}
			want += "\n  saved stack: demo\n  expected boot order: "
			if test.expected == nil {
				want += "[]"
			} else {
				want += "[disk network]"
			}
			want += "\n  saved boot order: [disk network]\n  hint: inspect the stack and retry 'vm stack up'"
			if err.Error() != want {
				t.Fatalf("error=%q, want %q", err.Error(), want)
			}
			saved, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(saved, machine) {
				t.Fatalf("rejected update changed machine: %+v", saved)
			}
		})
	}
}

func TestUpdateStackBootOrderValidatesAndOwnsPolicy(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine-id", Name: "node", Stack: "demo", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	machine, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	service := NewMachineService(store, nil, nil, nil)
	if _, err := service.UpdateStackBootOrder(t.Context(), machine.ID, "demo", nil, []string{domain.BootNetwork}); err == nil {
		t.Fatal("accepted invalid boot order")
	}
	desired := []string{domain.BootNetwork, domain.BootDisk}
	updated, err := service.UpdateStackBootOrder(t.Context(), machine.ID, "demo", nil, desired)
	if err != nil {
		t.Fatal(err)
	}
	desired[0] = domain.BootDisk
	if updated.BootOrder[0] != domain.BootNetwork {
		t.Fatal("updated policy aliases caller")
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.BootOrder, []string{domain.BootNetwork, domain.BootDisk}) || saved.State != domain.MachineStopped {
		t.Fatalf("saved=%+v", saved)
	}
}
