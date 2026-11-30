// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func teardownDevice(t *testing.T, s *Store) domain.VirtualDevice {
	t.Helper()
	d := domain.VirtualDevice{ID: "device-id", Name: "lab/device", Stack: "lab", Build: "/source", Library: "/device.so",
		Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "simple", Ports: devicetest.Ports("left", "right")},
		Ports:      []domain.DevicePort{{Name: "left", BindingID: "left-id", Policy: transport.Config{Version: 1, BindingID: "left-id", Port: "left"}}}}
	if err := s.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestStackTeardownFencesChildrenAndCompletion(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	d := teardownDevice(t, s)
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab"}); err != nil {
		t.Fatal(err)
	}
	m := domain.Machine{ID: "old", Name: "old", Stack: "lab", State: domain.MachineStopped}
	if err := s.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	plan := domain.StackTeardown{Stack: "lab", Machines: []string{m.ID}, Devices: []string{d.ID}}
	if err := s.BeginStackTeardown(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	want := "stack teardown is in progress\n  stack: lab\n  hint: retry 'vm stack down' to finish cleanup before changing this stack"
	operations := map[string]func() error{
		"machine": func() error {
			return s.Add(t.Context(), domain.Machine{ID: "new", Name: "new", Stack: "lab", State: domain.MachineStopped})
		},
		"network": func() error { return s.AddNetwork(t.Context(), domain.Network{ID: "new", Name: "new", Stack: "lab"}) },
		"volume": func() error {
			return s.AddVolume(t.Context(), domain.Volume{ID: "new", Name: "new", Stack: "lab", Phase: domain.VolumeCreating})
		},
		"device": func() error {
			return s.AddDevice(t.Context(), domain.VirtualDevice{ID: "new", Name: "new", Stack: "lab"})
		},
		"stack up":            func() error { return s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab"}) },
		"forget registration": func() error { return s.RemoveStackRegistration(t.Context(), "lab") },
		"pair": func() error {
			p := d.Ports[0]
			return s.SetDevicePeer(t.Context(), d.ID, p.Name, "", "", p.Policy, p.Policy)
		},
		"start": func() error {
			_, err := s.Update(t.Context(), m.ID, func(current *domain.Machine) error {
				current.Runtime = &domain.Runtime{Generation: "new-generation", Phase: domain.RuntimeLaunching}
				return nil
			})
			return err
		},
		"restart": func() error {
			_, err := s.Update(t.Context(), m.ID, func(current *domain.Machine) error {
				current.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}
				return nil
			})
			return err
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			err := operation()
			if diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != want {
				t.Fatalf("error=%v; want %s", err, want)
			}
		})
	}
	wantPending := "stack teardown still has pending resources\n  stack: lab\n  resource ID: old\n  hint: retry 'vm stack down' to finish cleanup"
	if err := s.FinishStackTeardown(t.Context(), "lab"); diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != wantPending {
		t.Fatalf("finish=%v", err)
	}
	if _, err := s.StackRegistration(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishStackTeardown(t.Context(), "lab"); err == nil {
		t.Fatal("finished with a device still present")
	}
	if err := s.BeginDeviceRemoval(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDeletingDevice(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishStackTeardown(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StackRegistration(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("registration=%v", err)
	}
	if _, err := s.StackTeardown(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("intent=%v", err)
	}
}

func TestDeviceDeletionFencesPairingAndAttachment(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	d := teardownDevice(t, s)
	if err := s.BeginDeviceRemoval(t.Context(), d.ID); err != nil {
		t.Fatal(err)
	}
	m := domain.Machine{ID: "machine", Name: "machine", Stack: "lab", State: domain.MachineStopped,
		Devices: []domain.DeviceAttachment{{Name: "device", DeviceID: d.ID, Source: d.Name, Port: "left", Library: d.Library}}}
	want := "device deletion is in progress\n  device ID: device-id\n  hint: retry 'vm stack down' to finish device cleanup"
	if err := s.Add(t.Context(), m); diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != want {
		t.Fatalf("attachment=%v", err)
	}
	p := d.Ports[0]
	if err := s.SetDevicePeer(t.Context(), d.ID, p.Name, "", "", p.Policy, p.Policy); diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != want {
		t.Fatalf("pairing=%v", err)
	}
	if _, err := s.Resolve(t.Context(), m.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("failed attachment left machine: %v", err)
	}
}

func TestAttachedDeviceCannotBeginDeletion(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	d := teardownDevice(t, s)
	m := domain.Machine{ID: "machine", Name: "machine", Stack: "lab", State: domain.MachineStopped,
		Devices: []domain.DeviceAttachment{{Name: "device", DeviceID: d.ID, Source: d.Name, Port: "left", Library: d.Library}}}
	if err := s.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	want := "device cannot be deleted while attached\n  device ID: device-id\n  hint: destroy the attached machines before retrying device cleanup"
	if err := s.BeginDeviceRemoval(t.Context(), d.ID); diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != want {
		t.Fatalf("removal=%v", err)
	}
	if _, err := s.Update(t.Context(), m.ID, func(*domain.Machine) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceDeletionRacesAttachmentAcrossStores(t *testing.T) {
	dir := t.TempDir()
	left, right := MustNew(dir), MustNew(dir)
	t.Cleanup(func() {
		if err := errors.Join(left.Close(), right.Close()); err != nil {
			t.Error(err)
		}
	})
	d := teardownDevice(t, left)
	m := domain.Machine{ID: "machine", Name: "machine", Stack: "lab", State: domain.MachineStopped,
		Devices: []domain.DeviceAttachment{{Name: "device", DeviceID: d.ID, Source: d.Name, Port: "left", Library: d.Library}}}
	start := make(chan struct{})
	attached, deleted := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		attached <- left.Add(t.Context(), m)
	}()
	go func() {
		<-start
		deleted <- right.BeginDeviceRemoval(t.Context(), d.ID)
	}()
	close(start)
	attachErr, deleteErr := <-attached, <-deleted
	if (attachErr == nil) == (deleteErr == nil) {
		t.Fatalf("exactly one operation must win: attachment=%v, deletion=%v", attachErr, deleteErr)
	}
	loser := attachErr
	want := "device deletion is in progress"
	if deleteErr != nil {
		loser, want = deleteErr, "device cannot be deleted while attached"
	}
	if d := diagnostic.Primary(loser); d == nil || d.Summary != want {
		t.Fatalf("unexpected losing operation: %v", loser)
	}
}

func TestDeviceMigrationPreservesExistingIdentity(t *testing.T) {
	dir := t.TempDir()
	db := openStoreAtMigrationVersion(t, dir, 41)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO virtual_devices(id,name,stack,build,library,descriptor) VALUES('old','lab/old','lab','/source','/device.so','{"abi":2,"name":"simple"}')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := MustNew(dir)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	devices, err := s.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].ID != "old" || devices[0].Phase != "ready" || devices[0].Library != "/device.so" {
		t.Fatalf("migrated devices=%+v", devices)
	}
}

func TestStackTeardownKeepsRetainedResourcesRegistered(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := s.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(t.Context(), domain.Machine{ID: "orphan", Name: "orphan", Stack: "lab", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab"}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishStackTeardown(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StackRegistration(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckStackActive(context.Background(), "lab"); err != nil {
		t.Fatal(err)
	}
}

func TestStackOperationClaimSerializesIndependentStores(t *testing.T) {
	dir := t.TempDir()
	left, right := MustNew(dir), MustNew(dir)
	t.Cleanup(func() {
		if err := errors.Join(left.Close(), right.Close()); err != nil {
			t.Error(err)
		}
	})
	release, err := left.ClaimStackOperation(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	unexpectedRelease, err := right.ClaimStackOperation(ctx, "lab")
	if unexpectedRelease != nil {
		if releaseErr := unexpectedRelease(); releaseErr != nil {
			t.Error(releaseErr)
		}
		t.Fatal("overlapping stack operations acquired independent claims")
	}
	want := "stack operation cannot be claimed\n  stack: lab\n  hint: wait for the current stack operation to finish and retry"
	if diagnostic.Primary(err) == nil || diagnostic.Primary(err).Error() != want || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("claim=%v; want deadline with diagnostic %s", err, want)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	retryRelease, err := right.ClaimStackOperation(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := retryRelease(); err != nil {
		t.Fatal(err)
	}
}

func TestStackTeardownRetryKeepsOriginalSelection(t *testing.T) {
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, id := range []string{"selected", "retained"} {
		if err := s.Add(t.Context(), domain.Machine{ID: id, Name: id, Stack: "lab", State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab", Machines: []string{"selected"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab", Force: true, Machines: []string{"selected", "retained"}}); err != nil {
		t.Fatal(err)
	}
	plan, err := s.StackTeardown(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Force || len(plan.Machines) != 1 || plan.Machines[0] != "selected" {
		t.Fatalf("retry changed the selection: %+v", plan)
	}
}

func TestTeardownAllowsOnlyCleanupAdoptionOfMissingRuntime(t *testing.T) {
	s := MustNew(t.TempDir())
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	machine := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", State: domain.MachineStopped}
	if err := s.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab", Machines: []string{machine.ID}}); err != nil {
		t.Fatal(err)
	}
	runtime := domain.Runtime{Generation: "survivor", Phase: domain.RuntimeRunning, PID: 42, ProcessStartTime: 73, HostBootID: "boot", PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}
	if _, err := s.Update(t.Context(), machine.ID, func(m *domain.Machine) error { m.State = domain.MachineRunning; m.Runtime = &runtime; return nil }); err == nil {
		t.Fatal("teardown accepted a new running runtime")
	}
	if err := s.AdoptMachineRuntimeForCleanup(t.Context(), machine.ID, runtime); err != nil {
		t.Fatal(err)
	}
	current, err := s.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != domain.MachineStopped || current.Runtime == nil || current.Runtime.Phase != domain.RuntimeCleaning || current.Runtime.PID != runtime.PID {
		t.Fatalf("unsafe adoption: %+v", current)
	}
	if err := s.AdoptMachineRuntimeForCleanup(t.Context(), machine.ID, runtime); err == nil {
		t.Fatal("replaced an existing runtime")
	}
}

func TestCleanupAdoptionRejectsIncompleteIdentity(t *testing.T) {
	s := MustNew(t.TempDir())
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	err := s.AdoptMachineRuntimeForCleanup(t.Context(), "node-id", domain.Runtime{Generation: "survivor"})
	want := "discovered runtime cleanup identity is incomplete\n  machine ID: node-id"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v want=%s", err, want)
	}
}
