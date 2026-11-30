// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func deviceBootLifecycle(t *testing.T) (*state.Store, *gatedMediaBackend, MachineService, domain.Volume) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	d := domain.VirtualDevice{ID: "device", Name: "board", Stack: "stack", Descriptor: device.Descriptor{ABI: 2, Name: "fixture", Ports: map[string]device.PCIInterface{"chip": {Chip: true, PowerControl: true}}}, Ports: []domain.DevicePort{{Name: "chip", BindingID: "binding"}}}
	if err := store.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "target", Name: "target", Stack: "stack", State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "board", DeviceID: d.ID, Source: d.Name, Port: "chip"}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetStackDeviceLifecycle(t.Context(), "stack", true); err != nil {
		t.Fatal(err)
	}
	devices, err := store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	runtime := &gatedMediaBackend{store: store}
	service := NewMachineService(store, nil, runtime, nil)
	digest := sha256.Sum256([]byte("media"))
	owner := domain.Volume{OwnerTargetID: "target", SizeBytes: 5, ContentSHA256: hex.EncodeToString(digest[:]), OwnerDevice: &domain.DeviceMediaOwner{DeviceID: "device", Port: "chip", BindingID: "binding", Epoch: devices[0].LifecycleEpoch}}
	return store, runtime, service, owner
}
func TestDeviceBootRunsOnceAndReturnsToDisk(t *testing.T) {
	store, runtime, service, owner := deviceBootLifecycle(t)
	machine, err := service.BootDeviceMedia(t.Context(), "target", func(context.Context) error { return nil }, owner, bytes.NewBufferString("media"))
	if err != nil {
		t.Fatal(err)
	}
	if machine.State != domain.MachineRunning || machine.BootIntent != nil || machine.BootSetting != nil || runtime.starts != 1 {
		t.Fatalf("machine=%+v starts=%d", machine, runtime.starts)
	}
	selection := runtime.startMachines[0].BootIntent.Option
	if selection.Source != domain.BootMedia || selection.Media == nil || selection.Media.OwnerDevice == nil || selection.Media.OwnerDevice.DeviceID != "device" {
		t.Fatalf("wrong boot=%+v", selection)
	}
	if _, err := service.Kill(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if runtime.startMachines[1].BootIntent.Option.Source != domain.BootDisk {
		t.Fatal("one-time media was replayed")
	}
	records, err := store.ListVolumes(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("record=%v error=%v", records, err)
	}
}
func TestDeviceBootRechecksOwnershipAtExecutionGate(t *testing.T) {
	store, runtime, service, owner := deviceBootLifecycle(t)
	runtime.beforeCommit = func(ctx context.Context) error { return store.SetStackDeviceLifecycle(ctx, "stack", false) }
	_, err := service.BootDeviceMedia(t.Context(), "target", func(context.Context) error { return nil }, owner, bytes.NewBufferString("media"))
	if err == nil || !strings.Contains(err.Error(), "authority") || runtime.alive {
		t.Fatalf("revoked media executed=%v error=%v", runtime.alive, err)
	}
}
func TestDeviceBootRejectsRunningTargetBeforeReading(t *testing.T) {
	store, runtime, service, owner := deviceBootLifecycle(t)
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
		m.State = domain.MachineRunning
		m.Runtime = &domain.Runtime{Generation: "running", Phase: domain.RuntimeRunning}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	source := bytes.NewBufferString("media")
	_, err := service.BootDeviceMedia(t.Context(), "target", func(context.Context) error { return nil }, owner, source)
	if err == nil || err.Error() != "device boot requires a powered-off chip without an accepted boot" || source.Len() != 5 || runtime.starts != 0 {
		t.Fatalf("error=%v remaining=%d starts=%d", err, source.Len(), runtime.starts)
	}
}
