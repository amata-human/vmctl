// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func TestResolveDeviceSelectors(t *testing.T) {
	store := MustNew(t.TempDir())
	defer closeTestResource(t, store)
	first := domain.VirtualDevice{ID: "abc111", Name: "lab/one"}
	second := domain.VirtualDevice{ID: "abc222", Name: "lab/two"}
	for _, dev := range []domain.VirtualDevice{first, second} {
		if err := store.AddDevice(t.Context(), dev); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{first.Name, first.ID, "ABC1"} {
		got, err := store.ResolveDevice(t.Context(), target)
		if err != nil || got.ID != first.ID {
			t.Fatalf("ResolveDevice(%q) = %q, %v", target, got.ID, err)
		}
	}
	_, err := store.ResolveDevice(t.Context(), "abc")
	want := "device reference is ambiguous\n  requested device: abc\n  matches:\n    abc111  lab/one\n    abc222  lab/two\n  hint: use the exact device name or a longer ID prefix"
	if !errors.Is(err, identifier.ErrAmbiguous) || err.Error() != want {
		t.Fatalf("ambiguous device error = %v, want %q", err, want)
	}
	_, err = store.ResolveDevice(t.Context(), "missing")
	if !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("missing device error = %v", err)
	}
}

func TestNativeBindingCannotBeClonedIntoAnotherMachine(t *testing.T) {
	store := &Store{}
	machine := domain.Machine{Name: "host0", State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "simple", DeviceID: "device-id", Port: "left"}}}
	err := store.ValidateMachineClone(machine)
	want := "machine with native device bindings cannot be cloned\n  machine: host0\n  hint: declare a new device and machine in a stack instead"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v; want %s", err, want)
	}
}
