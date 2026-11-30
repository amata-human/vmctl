// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func controllerStore(t *testing.T) (*Store, domain.VirtualDevice) {
	t.Helper()
	s := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, s) })
	d := domain.VirtualDevice{ID: "controller", Name: "board/power", Stack: "board", Library: "/controller", Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "power", Ports: map[string]device.PCIInterface{"host": {}, "chip": {}}}, Ports: []domain.DevicePort{{Name: "host", BindingID: "host-binding"}, {Name: "chip", BindingID: "chip-binding"}}}
	if err := s.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, p := range d.Ports {
		grant := "observe"
		if p.Name == "chip" {
			grant = "ensure_on"
		}
		m := domain.Machine{ID: p.Name, Name: p.Name, Stack: d.Stack, State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "power", DeviceID: d.ID, Source: d.Name, Port: p.Name, Library: d.Library, Lifecycle: []string{grant}}}}
		if err := s.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetStackDeviceLifecycle(t.Context(), d.Stack, true); err != nil {
		t.Fatal(err)
	}
	devices, err := s.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return s, devices[0]
}

func TestControllerGrantsPersistAndRevoke(t *testing.T) {
	s, d := controllerStore(t)
	p, err := s.DeviceLifecyclePort(t.Context(), d.ID, d.LifecycleEpoch, "chip", "ensure_on")
	if err != nil {
		t.Fatal(err)
	}
	if p.MachineID != "chip" || p.BindingID != "chip-binding" {
		t.Fatalf("port=%+v", p)
	}
	_, err = s.DeviceLifecyclePort(t.Context(), d.ID, d.LifecycleEpoch, "host", "ensure_on")
	want := "device lifecycle attachment authority is unavailable\n  device ID: controller\n  port: host\n  capability: ensure_on"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v", err)
	}
	if err := s.SetStackDeviceLifecycle(t.Context(), d.Stack, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceLifecyclePort(t.Context(), d.ID, d.LifecycleEpoch, "chip", "ensure_on"); err == nil {
		t.Fatal("revoked worker retained authority")
	}
	if err := s.SetStackDeviceLifecycle(t.Context(), d.Stack, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceLifecyclePort(t.Context(), d.ID, d.LifecycleEpoch, "chip", "ensure_on"); err == nil {
		t.Fatal("old epoch regained authority")
	}
}
