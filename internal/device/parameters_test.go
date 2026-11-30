// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"maps"
	"testing"
)

func TestDeviceParametersPersistAndStageChanges(t *testing.T) {
	s, ref, _ := imageService(t)
	input := map[string]string{"mac": "02:00:00:01:00:02"}
	d, err := s.EnsureImage(t.Context(), "lab", "nic", ref.Name(), input)
	if err != nil {
		t.Fatal(err)
	}
	input["mac"] = "changed"
	for i, port := range d.Ports {
		name := []string{"left", "right"}[i]
		m := domain.Machine{ID: name, Name: name, Stack: "lab", State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "nic", DeviceID: d.ID, Source: d.Name, Port: port.Name, Library: d.Library}}}
		if err := s.Store.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		got, err := s.Store.Resolve(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if got.Devices[0].Parameters["mac"] != "02:00:00:01:00:02" {
			t.Fatal("attachment lost creation parameters")
		}
	}

	for _, changed := range []map[string]string{nil, {"mac": "02:00:00:02:00:02"}} {
		desired, err := s.PrepareImage(t.Context(), "lab", "nic", ref.Name(), changed)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(desired.Parameters, changed) {
			t.Fatal("parameter update not staged")
		}
		saved, err := s.Resolve(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Parameters["mac"] != "02:00:00:01:00:02" {
			t.Fatal("preparation mutated live parameters")
		}
	}
	if err := s.Store.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Resolve(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Parameters["mac"] != "02:00:00:01:00:02" {
		t.Fatal("parameters not durable")
	}
	if _, err := s.PrepareImage(t.Context(), "lab", "nic", ref.Name(), saved.Parameters); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureParametersRequireCoordinatedUpdate(t *testing.T) {
	s, ref, _ := imageService(t)
	if _, err := s.EnsureImage(t.Context(), "lab", "nic", ref.Name()); err != nil {
		t.Fatal(err)
	}
	_, err := s.EnsureImage(t.Context(), "lab", "nic", ref.Name(), map[string]string{"mac": "02:00:00:01:00:02"})
	want := "device parameters changed\n  device: lab/nic\n  hint: run 'vm stack up' to apply parameter changes and restart attached machines"
	if err == nil || err.Error() != want {
		t.Fatalf("diagnostic: %v", err)
	}
}
