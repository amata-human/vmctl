// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"reflect"
	"testing"
)

func TestQEMUIdentityPersistsAcrossStop(t *testing.T) {
	store := MustNew(t.TempDir())
	identity := &domain.QEMURuntime{BuildID: "build", Version: "11.1.0", Directory: "/runtime/build", MachineType: "pc-q35-10.2"}
	machine := domain.Machine{ID: "bb000000-0000-4000-8000-000000000000", Name: "node", MachineType: "q35", State: domain.MachineRunning, Runtime: &domain.Runtime{QEMU: identity, Generation: "generation", Phase: domain.RuntimeRunning}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	got, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.QEMU, identity) || !reflect.DeepEqual(got.Runtime.QEMU, identity) || got.MachineType != identity.MachineType {
		t.Fatalf("identity did not round trip: %#v", got)
	}
	if _, err := store.Update(t.Context(), machine.ID, func(m *domain.Machine) error { m.State = domain.MachineStopped; m.Runtime = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err = store.Resolve(t.Context(), machine.ID)
	if err != nil || got.Runtime != nil || !reflect.DeepEqual(got.QEMU, identity) {
		t.Fatalf("last runtime was lost on stop: %#v %v", got, err)
	}
	if _, err := store.Update(t.Context(), machine.ID, func(m *domain.Machine) error {
		m.State = domain.MachineRunning
		m.Runtime = &domain.Runtime{Generation: "discovered", Phase: domain.RuntimeRunning}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err = store.Resolve(t.Context(), machine.ID)
	if err != nil || got.Runtime == nil || got.Runtime.QEMU != nil {
		t.Fatalf("unknown runtime inherited stale identity: %#v %v", got.Runtime, err)
	}

}
