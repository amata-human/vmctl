// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmmedia "github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/state"
)

func stoppedDestructionMachine() domain.Machine {
	return domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped}
}

func TestMachineDestructionRemovesOwnedVirtualMedia(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", State: domain.MachineStopped}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineStopped}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	payload := []byte("media filesystem image")
	digest := sha256.Sum256(payload)
	mediaService := vmmedia.NewService(store)
	mediaService.NewID = func() (string, error) { return "media-id", nil }
	created, err := mediaService.Create(t.Context(), domain.PowerBinding{BMCMachineID: bmc.ID, TargetMachineID: target.ID}, int64(len(payload)), hex.EncodeToString(digest[:]), bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	service := NewMachineServiceWithDependencies(MachineDependencies{Store: store, Backend: &fakeBackend{}, Media: mediaService})
	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: bmc.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveVolume(t.Context(), created.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("owned media after BMC destruction error = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(created.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned media storage after BMC destruction error = %v", err)
	}
}

func TestMachineServiceDestroysStoppedMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := stoppedDestructionMachine()
	machine.Env = map[string]string{"TOKEN": "destruction-secret"}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	machineDir := filepath.Join(store.Dir(), "machines", machine.ID)
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machineDir, "disk.qcow2"), []byte("overlay"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, nil)

	removed, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if removed.ID != machine.ID {
		t.Fatalf("removed machine = %#v", removed)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("removed machine resolve error = %v", err)
	}
	if _, err := os.Stat(machineDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed machine storage stat error = %v", err)
	}
}

func TestMachineServiceForceDestructionClearsPublicationsThenKills(t *testing.T) {
	store := state.MustNew(t.TempDir())
	publication := testPublication(8080, 80)
	machine := runningPublicationMachine(publication)
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := NewMachineService(store, nil, runtime, nil)

	_, err := service.Destroy(t.Context(), DestructionRequest{
		Target: "node", Force: true, RemovePublications: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := join(runtime.commands), "unpublish,kill"; got != want {
		t.Fatalf("runtime calls = %q, want %q", got, want)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("force-destroyed machine resolve error = %v", err)
	}
}

func TestMachineServiceDoesNotDestroyStoppedMachineWithUnresolvedRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := stoppedDestructionMachine()
	machine.Runtime = &domain.Runtime{
		Generation: "runtime-generation", Phase: domain.RuntimeLaunching,
		PIDFile: "/runtime/machine/runtime-generation/qemu.pid", QMPPath: "/runtime/machine/runtime-generation/qmp.sock",
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	_, err := service.Destroy(t.Context(), DestructionRequest{Target: machine.ID})
	if err == nil || !strings.Contains(err.Error(), "runtime recovery is required") {
		t.Fatalf("Destroy() error = %v, want recovery conflict", err)
	}
	if _, resolveErr := store.Resolve(t.Context(), machine.ID); resolveErr != nil {
		t.Fatalf("unresolved machine was removed: %v", resolveErr)
	}
	if len(runtime.commands) != 0 {
		t.Fatalf("runtime commands = %#v, want none", runtime.commands)
	}

	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: machine.ID, Force: true}); err != nil {
		t.Fatal(err)
	}
	if got := join(runtime.commands); got != "kill" {
		t.Fatalf("runtime commands = %q, want forced termination", got)
	}
}

func TestMachineServiceDestructionPreservesRemovalDiagnostics(t *testing.T) {
	tests := []struct {
		name    string
		machine domain.Machine
		want    string
		cause   error
	}{
		{
			name: "publications", machine: func() domain.Machine {
				machine := stoppedDestructionMachine()
				machine.Publications = []domain.PortPublication{testPublication(8080, 80)}
				return machine
			}(),
			want: "machine cannot be destroyed while ports are published\n" +
				"  machine: node\n" +
				"  published ports: 1\n" +
				"  hint: use 'vm rm --force node' to unpublish its ports and remove it",
		},
		{
			name: "running", machine: domain.Machine{
				ID: "machine-id", Name: "node", State: domain.MachineRunning,
				Runtime: &domain.Runtime{QMPPath: "/qmp"},
			},
			want: "machine cannot be destroyed\n" +
				"  machine: node\n" +
				"  current state: running\n" +
				"  required state: stopped\n" +
				"  hint: run 'vm stop node' first, or use 'vm rm --force node'",
			cause: state.ErrMachineRunning,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			if err := store.Add(t.Context(), test.machine); err != nil {
				t.Fatal(err)
			}
			service := NewMachineService(store, nil, &fakeBackend{}, nil)
			_, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"})
			if err == nil || err.Error() != test.want {
				t.Fatalf("Destroy error = %q, want %q", err, test.want)
			}
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Fatalf("Destroy error does not retain %v", test.cause)
			}
		})
	}
}

func TestMachineServiceDestructionRequiresExplicitStackPolicy(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := stoppedDestructionMachine()
	machine.Stack = "lab"
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, nil)

	_, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"})
	want := "machine is managed by a stack\n" +
		"  machine: node\n" +
		"  stack: lab\n" +
		"  hint: use 'vm stack rm \"lab\"' to destroy the owning stack"
	if err == nil || err.Error() != want {
		t.Fatalf("Destroy error = %q, want %q", err, want)
	}
	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: "node", AllowStackManaged: true}); err != nil {
		t.Fatal(err)
	}
}

func TestMachineServiceRejectsConcurrentDestructionChangeBeforeEffects(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := stoppedDestructionMachine()
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	change, err := service.destruction.prepare(t.Context(), DestructionRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.Publications = append(current.Publications, testPublication(8080, 80))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	_, err = service.destruction.execute(t.Context(), change)
	want := "machine changed during destruction\n" +
		"  machine: node\n" +
		"  change: saved lifecycle, ownership, or publication state changed\n" +
		"  hint: inspect the machine and retry destruction"
	if err == nil || err.Error() != want {
		t.Fatalf("destruction error = %q, want %q", err, want)
	}
	if !errors.Is(err, ErrDestructionChanged) {
		t.Fatal("destruction change does not retain ErrDestructionChanged")
	}
	if len(runtime.commands) != 0 {
		t.Fatalf("concurrent destruction change mutated runtime: %#v", runtime.commands)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); err != nil {
		t.Fatalf("concurrent destruction change removed machine: %v", err)
	}
}

func TestMachineServiceReportsOrphanedStorageAfterRemoval(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := stoppedDestructionMachine()
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	storageErr := errors.New("permission denied")
	service := NewMachineService(store, nil, &fakeBackend{}, nil)
	service.destruction.removeStorage = func(string) error { return storageErr }
	_, err := service.Destroy(t.Context(), DestructionRequest{Target: "node"})
	want := "machine was deleted but its storage could not be removed\n" +
		"  machine: node\n" +
		"  orphaned path: " + filepath.Join(store.Dir(), "machines", machine.ID) + "\n" +
		"  hint: inspect and remove the orphaned directory manually"
	if err == nil || err.Error() != want {
		t.Fatalf("Destroy error = %q, want %q", err, want)
	}
	if !errors.Is(err, storageErr) {
		t.Fatal("storage diagnostic does not retain filesystem failure")
	}
	if _, err := store.Resolve(t.Context(), machine.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("storage failure retained removed machine: %v", err)
	}
}

func TestDestructionRequiresRuntimeDiscoveryWhenSavedRuntimeIsMissing(t *testing.T) {
	store := state.MustNew(t.TempDir())
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	machine := stoppedDestructionMachine()
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	_, err := service.Destroy(t.Context(), DestructionRequest{Target: machine.ID})
	want := "machine runtime absence cannot be verified\n  machine: node\n  hint: retry with the runtime discovery provider available"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v want=%s", err, want)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); err != nil {
		t.Fatalf("machine removed without discovery: %v", err)
	}
}
