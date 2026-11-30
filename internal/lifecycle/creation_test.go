// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type creationMemoryStore struct {
	dir       string
	machines  map[string]domain.Machine
	events    *[]string
	addErr    error
	removeErr error
}

func newCreationMemoryStore(dir string, events *[]string) *creationMemoryStore {
	return &creationMemoryStore{dir: dir, machines: make(map[string]domain.Machine), events: events}
}

func (s *creationMemoryStore) Dir() string { return s.dir }

func (s *creationMemoryStore) ValidateMachineRegistration(context.Context, domain.Machine) error {
	return nil
}

func (s *creationMemoryStore) RegisterMachine(_ context.Context, machine domain.Machine) (domain.Machine, error) {
	*s.events = append(*s.events, "register-machine")
	if s.addErr != nil {
		return domain.Machine{}, s.addErr
	}
	s.machines[machine.ID] = machine
	return machine, nil
}

func (s *creationMemoryStore) Resolve(_ context.Context, target string) (domain.Machine, error) {
	machine, ok := s.machines[target]
	if !ok {
		return domain.Machine{}, errors.New("machine not found")
	}
	return machine, nil
}

func (*creationMemoryStore) VerifyMachineImage(context.Context, domain.Machine) error { return nil }

func (s *creationMemoryStore) Update(_ context.Context, target string, update func(*domain.Machine) error) (domain.Machine, error) {
	*s.events = append(*s.events, "save-machine")
	machine, ok := s.machines[target]
	if !ok {
		return domain.Machine{}, errors.New("machine not found")
	}
	if err := update(&machine); err != nil {
		return domain.Machine{}, err
	}
	s.machines[target] = machine
	return machine, nil
}

func (s *creationMemoryStore) Remove(_ context.Context, target string) (domain.Machine, error) {
	*s.events = append(*s.events, "remove-machine-registration")
	if s.removeErr != nil {
		return domain.Machine{}, s.removeErr
	}
	machine, ok := s.machines[target]
	if !ok {
		return domain.Machine{}, errors.New("machine not found")
	}
	delete(s.machines, target)
	return machine, nil
}

type creationDisk struct {
	events *[]string
	path   string
	err    error
}

func (d creationDisk) Clone(context.Context, domain.Image, string) (string, error) {
	*d.events = append(*d.events, "prepare-machine-disk")
	return d.path, d.err
}

type creationBackend struct {
	events   *[]string
	options  backend.StartOptions
	startErr error
}

func (b *creationBackend) Start(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	*b.events = append(*b.events, "start-runtime")
	b.options = options
	return &domain.Runtime{QMPPath: "/runtime/qmp"}, b.startErr
}

func (*creationBackend) Stop(context.Context, domain.Machine) error     { return nil }
func (*creationBackend) Kill(context.Context, domain.Machine) error     { return nil }
func (*creationBackend) Freeze(context.Context, domain.Machine) error   { return nil }
func (*creationBackend) Unfreeze(context.Context, domain.Machine) error { return nil }

func creationRequest(start bool) CreationRequest {
	image := &domain.Image{ID: "image-id", Tag: "base", Format: "qcow2", DiskPath: "/images/base.qcow2"}
	return CreationRequest{
		Machine: domain.Machine{
			ID: "machine-id", Name: "node", Image: image.Tag, BackingImageID: image.ID,
			CPUs: 2, MemoryMiB: 1024, Env: map[string]string{"TOKEN": "guest-secret"},
			State: domain.MachineStopped,
		},
		Image: image, Start: start,
		StartOptions: backend.StartOptions{WaitForCloudInit: true},
	}
}

func newTestCreationService(t *testing.T, events *[]string, runtime *creationBackend) (creationService, *creationMemoryStore) {
	t.Helper()
	store := newCreationMemoryStore(t.TempDir(), events)
	service := newCreationService(store, creationDisk{events: events, path: "/machines/node/disk.qcow2"}, transitionService{Backend: runtime})
	service.createConfigDrive = func(_ context.Context, _, _ string, _ map[string]string) (string, error) {
		*events = append(*events, "prepare-config-drive")
		return "/machines/node/config-drive.img", nil
	}
	service.removeStorage = func(string) error {
		*events = append(*events, "remove-machine-storage")
		return nil
	}
	return service, store
}

func TestCreationRejectsCatalogConflictBeforeStoragePreparation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "existing-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	var events []string
	runtime := &creationBackend{events: &events}
	service := newCreationService(store, creationDisk{events: &events}, transitionService{Backend: runtime})
	_, err := service.prepare(t.Context(), creationRequest(false))
	if !errors.Is(err, state.ErrNameExists) {
		t.Fatalf("prepare error = %v, want name conflict", err)
	}
	if len(events) != 0 {
		t.Fatalf("conflicting creation prepared storage: %#v", events)
	}
}

func TestUnnamedMachineCleanupErrorIdentifiesUnregisteredMachine(t *testing.T) {
	prepareErr := errors.New("disk preparation failed")
	removeErr := errors.New("disk cleanup failed")
	err := creationCleanupError(domain.Machine{ID: "new-id"}, "prepare machine disk", prepareErr, removeErr)
	want := "machine creation failed and cleanup was incomplete\n  machine ID: new-id\n  failed stage: prepare machine disk\n  recovery: machine registration or storage was preserved for inspection\n  hint: inspect saved machine state and its storage directory before retrying"
	if err == nil || err.Error() != want || !errors.Is(err, prepareErr) || !errors.Is(err, removeErr) {
		t.Fatalf("cleanup error = %v, want %q with both causes", err, want)
	}
}

func TestCreationRunsEffectsInExecutionOrder(t *testing.T) {
	var events []string
	runtime := &creationBackend{events: &events}
	service, store := newTestCreationService(t, &events, runtime)
	request := creationRequest(true)
	change, err := service.prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	running, err := service.execute(t.Context(), change, request)
	if err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"prepare-machine-disk", "prepare-config-drive", "register-machine", "save-machine", "start-runtime", "save-machine"}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %#v, want %#v", events, wantEvents)
	}
	if running.State != domain.MachineRunning || running.DiskPath == "" || running.ConfigDrivePath == "" {
		t.Fatalf("running machine = %#v", running)
	}
	if !runtime.options.WaitForCloudInit {
		t.Fatal("creation did not pass start options to the runtime")
	}
	if stored := store.machines[request.Machine.ID]; stored.State != domain.MachineRunning {
		t.Fatalf("stored machine = %#v", stored)
	}
}

func TestCreationCleansPartialStorageAfterDiskFailure(t *testing.T) {
	var events []string
	runtime := &creationBackend{events: &events}
	service, store := newTestCreationService(t, &events, runtime)
	diskErr := errors.New("clone failed")
	service.disk = creationDisk{events: &events, err: diskErr}
	request := creationRequest(false)
	change, err := service.prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.execute(t.Context(), change, request)
	if !errors.Is(err, diskErr) {
		t.Fatalf("creation error = %v, want disk failure", err)
	}
	wantEvents := []string{"prepare-machine-disk", "remove-machine-storage"}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %#v, want %#v", events, wantEvents)
	}
	if len(store.machines) != 0 {
		t.Fatalf("disk failure registered machines: %#v", store.machines)
	}
}

func TestCreationPreservesAcceptedBootAfterStartFailure(t *testing.T) {
	var events []string
	startErr := errors.New("start failed")
	runtime := &creationBackend{events: &events, startErr: startErr}
	service, store := newTestCreationService(t, &events, runtime)
	request := creationRequest(true)
	request.Machine.Env = nil
	change, err := service.prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.execute(t.Context(), change, request)
	if !errors.Is(err, startErr) {
		t.Fatalf("creation error = %v, want start failure", err)
	}
	wantEvents := []string{"prepare-machine-disk", "register-machine", "save-machine", "start-runtime"}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %#v, want %#v", events, wantEvents)
	}
	if len(store.machines) != 1 || store.machines[request.Machine.ID].BootIntent == nil {
		t.Fatalf("start failure lost accepted boot: %#v", store.machines)
	}
}

func TestAcceptedCreationDoesNotAttemptDestructiveCompensation(t *testing.T) {
	var events []string
	failure := errors.New("start failed")
	runtime := &creationBackend{events: &events, startErr: failure}
	service, store := newTestCreationService(t, &events, runtime)
	store.removeErr = errors.New("registration removal must not run")
	service.removeStorage = func(string) error {
		t.Error("storage removal ran after acceptance")
		return errors.New("unexpected removal")
	}
	request := creationRequest(true)
	request.Machine.Env = nil
	change, err := service.prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.execute(t.Context(), change, request); !errors.Is(err, failure) {
		t.Fatalf("original cause lost: %v", err)
	}
	if store.machines[request.Machine.ID].BootIntent == nil {
		t.Fatal("creation discarded accepted boot")
	}
	for _, event := range events {
		if event == "remove-machine-registration" || event == "remove-machine-storage" {
			t.Fatalf("destructive compensation: %v", events)
		}
	}
}

func TestCreationPreservesRegistrationAndStorageOnRuntimeDisagreement(t *testing.T) {
	var events []string
	startErr := errors.New("start failed")
	releaseErr := errors.New("network release failed")
	runtime := &creationBackend{events: &events, startErr: startErr}
	service, store := newTestCreationService(t, &events, runtime)
	service.lifecycle.Network = orderedNetwork{events: &events, releaseErr: releaseErr}
	request := creationRequest(true)
	request.Machine.Env = nil
	change, err := service.prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.execute(t.Context(), change, request)
	for _, want := range []error{startErr} {
		if !errors.Is(err, want) {
			t.Fatalf("creation error does not retain %q: %v", want, err)
		}
	}
	if _, exists := store.machines[request.Machine.ID]; !exists {
		t.Fatal("runtime disagreement removed the machine registration")
	}
	for _, event := range events {
		if event == "remove-machine-registration" || event == "remove-machine-storage" {
			t.Fatalf("runtime disagreement performed unsafe outer cleanup: %#v", events)
		}
	}
}

func (s *creationMemoryStore) CompleteBoot(ctx context.Context, id, intentID string, complete func(*domain.Machine) error) (domain.Machine, error) {
	return s.Update(ctx, id, complete)
}
