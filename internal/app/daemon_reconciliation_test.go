// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestDaemonRequestsDoNotSweepUnrelatedMachines(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	for _, machine := range []domain.Machine{
		{ID: "unrelated", Name: "unrelated", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/unavailable/qemu.pid"}},
		{ID: "target", Name: "target", State: domain.MachineStopped},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	backend := &requestRecoveryTrap{}
	factory := NewRuntimeFactory(RuntimeDependencies{Backend: backend})
	runtime, err := factory(t.Context(), Scope{StateDir: directory, DaemonRequest: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	for name, operation := range map[string]func() error{
		"list machines":    func() error { _, err := runtime.Machines.List(t.Context(), ListMachinesRequest{}); return err },
		"list images":      func() error { _, err := runtime.Images.List(t.Context(), ListImagesRequest{}); return err },
		"list networks":    func() error { _, err := runtime.Networks.List(t.Context(), ListNetworksRequest{}); return err },
		"list volumes":     func() error { _, err := runtime.Volumes.List(t.Context(), ListVolumesRequest{}); return err },
		"list deployments": func() error { _, err := runtime.Stacks.ListDeployments(t.Context(), StackCatalogRequest{}); return err },
		"inspect machine": func() error {
			_, err := runtime.Machines.Inspect(t.Context(), MachineTargetRequest{Target: "target"})
			return err
		},
		"inspect exact machine": func() error {
			_, err := runtime.Machines.InspectExact(t.Context(), MachineTargetRequest{Target: "target"})
			return err
		},
		"stop stopped machine": func() error {
			_, err := runtime.Machines.Stop(t.Context(), MachineTargetRequest{Target: "target"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			backend.observations = 0
			if err := operation(); err != nil {
				t.Fatal(err)
			}
			if backend.observations != 0 {
				t.Fatalf("daemon request swept unrelated machine %d times", backend.observations)
			}
		})
	}
	t.Run("mutation validation", func(t *testing.T) {
		backend.observations = 0
		_, err := runtime.Machines.Start(t.Context(), StartMachineRequest{Target: "missing-target"})
		if !errors.Is(err, identifier.ErrNotFound) {
			t.Fatalf("start missing target: got %v, want not-found", err)
		}
		if backend.observations != 0 {
			t.Fatalf("invalid mutation swept unrelated machine %d times", backend.observations)
		}
	})
	// BMC operations construct their own daemon-scoped runtime. They must use
	// the same recovery policy even though they do not enter through the CLI.
	executor := powerExecutor{factory: factory, stderr: io.Discard}
	for name, operation := range map[string]func() error{
		"BMC inspect": func() error {
			_, err := executor.Inspect(t.Context(), directory, "target", vmdconfig.Default())
			return err
		},
		"BMC stop stopped machine": func() error {
			return executor.Apply(t.Context(), directory, "target", "GracefulShutdown", vmdconfig.Default())
		},
	} {
		t.Run(name, func(t *testing.T) {
			backend.observations = 0
			if err := operation(); err != nil {
				t.Fatal(err)
			}
			if backend.observations != 0 {
				t.Fatalf("BMC request swept unrelated machine %d times", backend.observations)
			}
		})
	}
}

func TestDaemonRequestDoesNotDependOnRecoveryCallback(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	if err := store.Add(t.Context(), domain.Machine{ID: "stopped", Name: "stopped", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// A daemon-served observation must not invoke maintenance, even if the
	// recovery hook would block until the request deadline.
	calls := 0
	factory := NewRuntimeFactory(RuntimeDependencies{MachineRecovery: func(*state.Store) func(context.Context, string) error {
		return func(context.Context, string) error {
			calls++
			t.Error("daemon observation invoked recovery")
			return nil
		}
	}})
	runtime, err := factory(t.Context(), Scope{StateDir: directory, DaemonRequest: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := runtime.Machines.List(t.Context(), ListMachinesRequest{}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("recovery calls=%d", calls)
	}
}
