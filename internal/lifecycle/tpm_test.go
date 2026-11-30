// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

// TPM state lives in the machine's storage directory, so destroying the
// machine destroys its TPM identity; one CA at the state root signs every TPM.
func TestRuntimeStartOptionsLocateMachineTPM(t *testing.T) {
	dir := t.TempDir()
	service := transitionService{StateDirectory: dir}
	options, err := service.runtimeStartOptions(t.Context(), domain.Machine{ID: "node", Name: "node", TPM: true}, backend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := backend.TPMOptions{StateDirectory: filepath.Join(dir, "machines", "node", "tpm"), CertificateAuthorityDirectory: filepath.Join(dir, "tpm-ca")}
	if options.TPM == nil || *options.TPM != want {
		t.Fatalf("TPM options = %+v, want %+v", options.TPM, want)
	}
	storage, err := destructionStoragePath(dir, "node")
	if err != nil || filepath.Dir(options.TPM.StateDirectory) != storage {
		t.Fatalf("TPM state %q is outside machine storage %q: %v", options.TPM.StateDirectory, storage, err)
	}
	options, err = service.runtimeStartOptions(t.Context(), domain.Machine{ID: "node", Name: "node"}, backend.StartOptions{TPM: &want})
	if err != nil || options.TPM != nil {
		t.Fatalf("TPM options for a machine without TPM = %+v, %v", options.TPM, err)
	}
}

func TestRuntimeStartOptionsRejectUnsafeTPMIdentity(t *testing.T) {
	service := transitionService{StateDirectory: t.TempDir()}
	if _, err := service.runtimeStartOptions(t.Context(), domain.Machine{ID: "../node", Name: "node", TPM: true}, backend.StartOptions{}); err == nil {
		t.Fatal("accepted a TPM path outside machine storage")
	}
}

func TestUpdateStackResourcesTogglesTPM(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "node", Name: "node", Stack: "demo", State: domain.MachineStopped, CPUs: 2, MemoryMiB: 2048, DiskPath: "/existing/disk.qcow2"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	expected := StackMachineResources{CPUs: 2, MemoryMiB: 2048}
	for _, enabled := range []bool{true, false} {
		desired := expected
		desired.TPM = enabled
		if _, err := service.UpdateStackResources(t.Context(), machine.ID, "demo", expected, desired); err != nil {
			t.Fatal(err)
		}
		got, err := store.Resolve(t.Context(), machine.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.TPM != enabled || got.ID != machine.ID || got.DiskPath != machine.DiskPath {
			t.Fatalf("unexpected machine: %+v", got)
		}
		expected = desired
	}
}

func addMachineWithTPMState(t *testing.T) (*state.Store, domain.Machine, string) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	machine := stoppedDestructionMachine()
	machine.TPM = true
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	storage := filepath.Join(store.Dir(), "machines", machine.ID)
	for _, name := range []string{"tpm", "tpm.manufacturing"} {
		if err := os.MkdirAll(filepath.Join(storage, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(storage, name, "tpm2-00.permall"), []byte("ek"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return store, machine, storage
}

// Deleting the machine record first and the storage after left the TPM
// state, including its endorsement key, on disk when the delete was
// interrupted in between, and a retry could no longer resolve the machine.
// The TPM state is removed before the record.
func TestMachineDestructionRemovesTPMStateBeforeRecord(t *testing.T) {
	store, machine, storage := addMachineWithTPMState(t)
	interrupted := errors.New("interrupted after removing the machine record")
	service := NewMachineService(store, nil, &fakeBackend{}, nil)
	service.destruction.removeStorage = func(path string) error {
		if path == storage {
			return interrupted
		}
		return os.RemoveAll(path)
	}
	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"}); !errors.Is(err, interrupted) {
		t.Fatalf("Destroy error = %v, want the injected storage failure", err)
	}
	for _, name := range []string{"tpm", "tpm.manufacturing"} {
		if _, err := os.Stat(filepath.Join(storage, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived a delete interrupted after the record was removed: %v", name, err)
		}
	}
	if _, err := store.Resolve(t.Context(), machine.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("machine record resolve error = %v", err)
	}
}

// A failure while removing the TPM state keeps the machine record, so the
// delete can be retried and finishes.
func TestMachineDestructionRetriesAfterTPMStateRemovalFailure(t *testing.T) {
	store, machine, storage := addMachineWithTPMState(t)
	failure := errors.New("permission denied")
	service := NewMachineService(store, nil, &fakeBackend{}, nil)
	service.destruction.removeStorage = func(string) error { return failure }
	_, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"})
	want := "machine TPM state could not be removed\n" +
		"  machine: node\n" +
		"  TPM state: " + filepath.Join(storage, "tpm") + "\n" +
		"  hint: retry the delete; the machine is kept until its TPM state is removed"
	if err == nil || err.Error() != want || !errors.Is(err, failure) {
		t.Fatalf("Destroy error = %q, want %q with preserved cause", err, want)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); err != nil {
		t.Fatalf("TPM state failure removed the machine record: %v", err)
	}
	service.destruction.removeStorage = nil
	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(storage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retried delete left storage: %v", err)
	}
}
