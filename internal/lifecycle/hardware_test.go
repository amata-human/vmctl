// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackHardwareMembershipKeepsMachineDiskAndSurvivingPositions(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, id := range []string{"a", "b", "c"} {
		if err := store.AddVolume(t.Context(), domain.Volume{ID: id, Name: id, Type: domain.VolumeTypeData, Phase: domain.VolumeReady, Path: filepath.Join(store.Dir(), id+".raw"), SizeBytes: 4096}); err != nil {
			t.Fatal(err)
		}
	}
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "root-disk"}, {ID: "volume:a"}, {ID: "volume:b"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", Arch: "x86_64", State: domain.MachineStopped, DiskPath: "/original/disk.qcow2", Hardware: layout, Volumes: []domain.VolumeAttachment{{VolumeID: "a"}, {VolumeID: "b"}}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.ResolveVolume(t.Context(), "c")
	if err != nil {
		t.Fatal(err)
	}
	expected := StackMachineHardware{Devices: saved.Devices, Volumes: saved.Volumes}
	desired := StackMachineHardware{Volumes: []domain.VolumeAttachment{saved.Volumes[1], {VolumeID: c.ID, Type: c.Type, Path: c.Path}}}
	service := NewMachineService(store, nil, nil, nil)
	updated, err := service.UpdateStackHardware(t.Context(), saved.ID, "lab", expected, desired)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != saved.ID || updated.DiskPath != saved.DiskPath || !reflect.DeepEqual(updated.Hardware, layout) {
		t.Fatal("hardware update replaced the machine or its saved map")
	}
	prepared, err := qemubackend.NewWithClient(qemudry.New(t.TempDir())).PrepareStart(t.Context(), updated, domain.NetworkAttachment{}, backend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	before, err := layout.Lookup("volume:b")
	if err != nil {
		t.Fatal(err)
	}
	after, err := prepared.Hardware.Lookup("volume:b")
	if err != nil {
		t.Fatal(err)
	}
	if before.Address != after.Address {
		t.Fatal("surviving volume moved")
	}
	freed, err := layout.Lookup("volume:a")
	if err != nil {
		t.Fatal(err)
	}
	added, err := prepared.Hardware.Lookup("volume:c")
	if err != nil {
		t.Fatal(err)
	}
	if added.Address != freed.Address {
		t.Fatal("new volume did not reuse the first free position")
	}
	_, err = service.UpdateStackHardware(t.Context(), saved.ID, "lab", expected, desired)
	want := "stack machine hardware changed during reconciliation\n  machine: node\n  expected stack: lab\n  saved stack: lab\n  current state: stopped\n  change: volume attachments changed\n  expected volume IDs: a, b\n  saved volume IDs: b, c\n  hint: stop the guest and retry 'vm stack up'"
	if !errors.Is(err, ErrMachineHardwareChanged) || err.Error() != want {
		t.Fatalf("error=%v; want %s", err, want)
	}
}

func TestHardwareRemovalIncludesNativeDeviceUplink(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	device := domain.VirtualDevice{ID: "device-id", Name: "lab/device", Stack: "lab", Library: "/device.so", Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "simple", Ports: devicetest.Ports("left", "right")}, Ports: []domain.DevicePort{{Name: "left", BindingID: "left-id", Policy: transport.Config{Version: 1, BindingID: "left-id", Port: "left"}}}}
	if err := store.AddDevice(t.Context(), device); err != nil {
		t.Fatal(err)
	}
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "device:nic", Requested: "0000:01:00.0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", State: domain.MachineStopped, Hardware: layout, Devices: []domain.DeviceAttachment{{Name: "nic", DeviceID: device.ID, Source: device.Name, Port: "left", Library: device.Library, PCIAddress: "0000:01:00.0"}}, NICs: []domain.MachineNIC{{NativeDevice: "nic", NetworkID: "fabric-id", NetworkName: "fabric"}}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	invalid := StackMachineHardware{Devices: append([]domain.DeviceAttachment(nil), saved.Devices...), Volumes: saved.Volumes, NICs: saved.NICs}
	invalid.Devices[0].PCIAddress = "0000:02:00.0"
	_, err = service.UpdateStackHardware(t.Context(), saved.ID, "lab", StackMachineHardware{Devices: saved.Devices, Volumes: saved.Volumes, NICs: saved.NICs}, invalid)
	want := "explicit PCI request changes a saved hardware position\n  machine: node\n  device: device:nic\n  saved PCI address: 0000:01:00.0\n  requested PCI address: 0000:02:00.0\n  hint: recreate the machine to change an existing device's PCI address"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
	unchanged, err := store.Resolve(t.Context(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, unchanged) {
		t.Fatal("rejected hardware change altered saved machine")
	}
	updated, err := service.UpdateStackHardware(t.Context(), saved.ID, "lab", StackMachineHardware{Devices: saved.Devices, Volumes: saved.Volumes, NICs: saved.NICs}, StackMachineHardware{})
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Devices) != 0 || len(updated.NICs) != 0 {
		t.Fatal("native device and uplink were not removed together")
	}
}
