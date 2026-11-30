// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stack

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/state"
)

func (r *recordingRuntime) UpdateMachineHardware(ctx context.Context, target, stack string, expected, desired lifecycle.StackMachineHardware) (domain.Machine, error) {
	r.events = append(r.events, "update-hardware:"+target)
	if r.store != nil {
		return lifecycle.NewMachineService(r.store, nil, nil, nil).UpdateStackHardware(ctx, target, stack, expected, desired)
	}
	return domain.Machine{ID: target, State: domain.MachineStopped, Devices: desired.Devices, Volumes: desired.Volumes, NICs: desired.NICs}, nil
}
func TestStackHardwareRemovalRestartsWithoutRecreatingMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	volume := domain.Volume{ID: "data-id", Name: "demo/data", Stack: "demo", Type: domain.VolumeTypeData, Phase: domain.VolumeReady, SizeBytes: 4096, Path: filepath.Join(store.Dir(), "data.raw")}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "root-disk"}, {ID: "volume:data-id"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.Hardware = layout
	machine.Runtime = &domain.Runtime{Generation: "old", Phase: domain.RuntimeRunning, BootID: "old"}
	machine.Volumes = []domain.VolumeAttachment{{VolumeID: volume.ID, Type: volume.Type, Path: volume.Path}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{store: store}
	service := NewStackService(store, runtime)
	config := Config{Version: FormatVersionV6, Name: "demo", VMs: map[string]VMConfig{"node": {Image: "base", NICs: []NICConfig{}}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(machine, nil)
	request := UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}}
	_, err = service.Up(t.Context(), config, targets, request)
	var restart *GuestRestartRequiredError
	if !errors.As(err, &restart) || len(runtime.events) != 0 {
		t.Fatalf("restart authorization = %v, effects=%v", err, runtime.events)
	}
	request.RestartAuthorized = true
	request.ForceRestart = true
	if _, err := service.Up(t.Context(), config, targets, request); err != nil {
		t.Fatal(err)
	}
	want := []string{"kill:" + machine.ID, "update-hardware:" + machine.ID, "start:" + machine.ID, "inspect-exports:demo"}
	if !reflect.DeepEqual(runtime.events, want) {
		t.Fatalf("events=%v, want %v", runtime.events, want)
	}
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Volumes) != 0 || !reflect.DeepEqual(saved.Hardware, layout) {
		t.Fatal("removal did not preserve the machine's PCI map")
	}
}

func TestStackHardwareAddressChangeRejectedBeforeRestart(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	layout, err := pciplan.Plan("node", []pciplan.Device{{ID: "device:native", Requested: "0000:01:00.0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	device := domain.VirtualDevice{ID: "device-id", Name: "demo/device", Stack: "demo", Library: "/device.so", Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "simple", Ports: devicetest.Ports("left", "right")}, Ports: []domain.DevicePort{{Name: "left", BindingID: "left-id", Policy: transport.Config{Version: 1, BindingID: "left-id", Port: "left"}}}}
	if err := store.AddDevice(t.Context(), device); err != nil {
		t.Fatal(err)
	}
	machine := matchingStackMachine(domain.MachineRunning, nil)
	machine.Devices = []domain.DeviceAttachment{{Name: "native", DeviceID: device.ID, Source: device.Name, Port: "left", Library: device.Library, Descriptor: device.Descriptor, PCIAddress: "0000:01:00.0"}}
	machine.Hardware = layout
	machine.Runtime = &domain.Runtime{Generation: "old", Phase: domain.RuntimeRunning, BootID: "old", Hardware: layout}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	before, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{store: store}
	service := NewStackService(store, runtime)
	config := Config{Version: FormatVersionV6, Name: "demo", VMs: map[string]VMConfig{"node": {Image: "base"}}}
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	resolved := matchingResolvedStackMachine(before, nil)
	resolved.Devices = append([]domain.DeviceAttachment(nil), before.Devices...)
	resolved.Devices[0].PCIAddress = "0000:02:00.0"
	_, err = service.Up(t.Context(), config, targets, UpRequest{Config: config, Machines: map[string]ResolvedMachine{"node": resolved}, RestartAuthorized: true, ForceRestart: true})
	want := "explicit PCI request changes a saved hardware position\n  machine: node\n  device: device:native\n  saved PCI address: 0000:01:00.0\n  requested PCI address: 0000:02:00.0\n  hint: recreate the machine to change an existing device's PCI address"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
	if len(runtime.events) != 0 {
		t.Fatalf("rejected hardware change caused effects: %v", runtime.events)
	}
	after, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("rejected hardware change changed saved machine")
	}
}

func TestLegacyRuntimeNICAdditionRequiresRestart(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		machine := matchingStackMachine(domain.MachineRunning, nil)
		machine.Runtime = &domain.Runtime{NetworkTopologyVersion: version}
		plan, err := planStackMachineNICs(matchingResolvedStackMachine(machine, []domain.MachineNIC{{NetworkID: "data", NetworkName: "data"}}).Spec, machine)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.recycle {
			t.Fatalf("topology %d without a saved layout must restart", version)
		}
	}
}

func stackTestHardware(t *testing.T, nics []domain.MachineNIC) *pciplan.Layout {
	t.Helper()
	var inventory []pciplan.Device
	for _, nic := range nics {
		if nic.NativeDevice == "" {
			inventory = append(inventory, pciplan.Device{ID: "nic:" + nic.AttachmentID})
		}
	}
	layout, err := pciplan.Plan("node", inventory, nil)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}
