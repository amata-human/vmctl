// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/action"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

// These are actual observations, not a Go reimplementation of TLA+ transitions.
// The external runner normalizes opaque IDs and checks them against the model.
type bootModelObservation struct {
	Boundary   string              `json:"boundary"`
	State      domain.MachineState `json:"state"`
	Phase      string              `json:"phase"`
	Generation string              `json:"generation"`
	Process    string              `json:"process"`
	Intent     string              `json:"intent"`
	Original   string              `json:"original"`
	Setting    string              `json:"setting"`
	Reserved   string              `json:"reserved"`
	Blocked    bool                `json:"blocked"`
	Daemon     bool                `json:"daemon"`
	Client     bool                `json:"client"`
}

type bootModelTrace struct {
	fixture      *startRecoveryFixture
	observations []bootModelObservation
	beforeCommit func() error
	afterCommit  func() error
}

func (r *bootModelTrace) capture(ctx context.Context, boundary string) error {
	machine, err := r.fixture.store.Resolve(context.WithoutCancel(ctx), recoveryMachineID)
	if err != nil {
		return fmt.Errorf("capture lifecycle model observation: %w", err)
	}
	observed := bootModelObservation{Boundary: boundary, State: machine.State,
		Phase: "none", Process: "absent", Daemon: true, Client: true}
	if machine.Runtime != nil {
		observed.Phase = string(machine.Runtime.Phase)
		observed.Generation = machine.Runtime.Generation
	}
	if machine.BootIntent != nil {
		observed.Intent = machine.BootIntent.ID
		observed.Original = machine.BootIntent.OriginalGeneration
		observed.Reserved = machine.BootIntent.SettingID
		observed.Blocked = machine.BootIntent.Obstruction != ""
	}
	if machine.BootSetting != nil {
		observed.Setting = machine.BootSetting.ID
	}
	if runtime, ok := r.fixture.runtime.Machines()[recoveryMachineID]; ok {
		switch runtime.State {
		case toolqemu.RuntimeRunning:
			observed.Process = "executing"
		case toolqemu.RuntimePaused:
			observed.Process = "paused"
		case toolqemu.RuntimeStopped:
		default:
			return fmt.Errorf("unsupported observed process state %q", runtime.State)
		}
	}
	r.observations = append(r.observations, observed)
	return nil
}

func (r *bootModelTrace) Before(ctx context.Context, description string) error {
	if description == "complete accepted boot" && r.beforeCommit != nil {
		hook := r.beforeCommit
		r.beforeCommit = nil
		if err := hook(); err != nil {
			return err
		}
	}
	return nil
}

func (r *bootModelTrace) After(ctx context.Context, description string, _ action.Outcome) error {
	// The nested dry QEMU action holds its mutex. Observe at its outer boundary
	// instead, after both QEMU and SQLite release their implementation locks.
	switch description {
	case "update machine state", "launch machine runtime", "complete accepted boot", "reconcile machine runtime state":
		if err := r.capture(ctx, description); err != nil {
			return err
		}
	}
	if description == "complete accepted boot" && r.afterCommit != nil {
		hook := r.afterCommit
		r.afterCommit = nil
		return hook()
	}
	return nil
}

func (r *bootModelTrace) export(t *testing.T, name string) {
	t.Helper()
	directory := os.Getenv("VM_LIFECYCLE_TRACE_DIR")
	if directory == "" {
		return
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(r.observations, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name+".json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMachineBootModelTraces(t *testing.T) {
	for _, scenario := range []string{"start", "before-completion", "after-completion", "newer-selection", "exit-after-completion"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newStartRecoveryFixture(t)
			t.Cleanup(func() {
				if err := fixture.store.Close(); err != nil {
					t.Error(err)
				}
			})
			trace := &bootModelTrace{fixture: &fixture}
			ctx := action.WithController(t.Context(), trace)
			if err := trace.capture(ctx, "initial"); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.store.Update(ctx, recoveryMachineID, func(m *domain.Machine) error {
				m.BootSetting = testNetworkSetting(true)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			switch scenario {
			case "before-completion":
				trace.beforeCommit = func() error { return recoverymatrix.ErrInjected }
			case "after-completion":
				trace.afterCommit = func() error { return recoverymatrix.ErrInjected }
			case "newer-selection":
				trace.beforeCommit = func() error {
					_, err := fixture.store.Update(t.Context(), recoveryMachineID, func(m *domain.Machine) error {
						m.BootSetting = &domain.BootSetting{ID: "newer-selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}
						return nil
					})
					if err != nil {
						return err
					}
					return trace.capture(t.Context(), "newer selection accepted")
				}
			}
			_, startErr := fixture.service.Start(ctx, recoveryMachineID)
			if trace.beforeCommit != nil || trace.afterCommit != nil {
				t.Fatal("boot completion injection boundary was not reached")
			}
			if scenario == "before-completion" {
				if !errors.Is(startErr, recoverymatrix.ErrInjected) {
					t.Fatalf("start error = %v, want injected interruption", startErr)
				}
			} else if startErr != nil {
				t.Fatal(startErr)
			}
			if err := trace.capture(ctx, "start returned"); err != nil {
				t.Fatal(err)
			}

			beforeRecovery, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "before-completion" && (beforeRecovery.BootIntent == nil || beforeRecovery.State != domain.MachineStopped || trace.observations[len(trace.observations)-1].Process != "executing") {
				t.Fatalf("interruption did not retain executing uncommitted boot: %+v", beforeRecovery)
			}
			// Reopen SQLite and reconstruct the service while retaining external reality.
			directory := fixture.store.Dir()
			if err := fixture.store.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := state.New(directory)
			if err != nil {
				t.Fatal(err)
			}
			fixture.store = store
			fixture.service = NewMachineService(store, nil, qemubackend.NewWithClient(fixture.runtime), nil)
			if err := trace.capture(ctx, "service reconstructed"); err != nil {
				t.Fatal(err)
			}
			if err := fixture.service.Recover(ctx, recoveryMachineID); err != nil {
				t.Fatal(err)
			}
			if err := trace.capture(ctx, "recovered"); err != nil {
				t.Fatal(err)
			}
			recovered, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
			if err != nil {
				t.Fatal(err)
			}
			if recovered.State != domain.MachineRunning || recovered.Runtime == nil || recovered.BootIntent != nil || recovered.Runtime.Generation != beforeRecovery.Runtime.Generation {
				t.Fatalf("recovery failed to complete the original generation: %+v", recovered)
			}
			if scenario == "newer-selection" {
				if recovered.BootSetting == nil || recovered.BootSetting.ID != "newer-selection" {
					t.Fatalf("newer selection consumed: %+v", recovered.BootSetting)
				}
			} else if recovered.BootSetting != nil {
				t.Fatalf("reserved one-shot selection not consumed: %+v", recovered.BootSetting)
			}

			if scenario == "exit-after-completion" {
				runtime := fixture.runtime.Machines()[recoveryMachineID]
				if err := fixture.runtime.Kill(t.Context(), toolqemu.Target{ID: recoveryMachineID, Runtime: runtime.Runtime}); err != nil {
					t.Fatal(err)
				}
				if err := trace.capture(ctx, "guest exited"); err != nil {
					t.Fatal(err)
				}
				if err := fixture.service.Recover(ctx, recoveryMachineID); err != nil {
					t.Fatal(err)
				}
				if err := fixture.service.Recover(ctx, recoveryMachineID); err != nil {
					t.Fatal(err)
				}
				if err := trace.capture(ctx, "exited runtime recovered twice"); err != nil {
					t.Fatal(err)
				}
				stopped, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
				if err != nil {
					t.Fatal(err)
				}
				if stopped.State != domain.MachineStopped || stopped.Runtime != nil || stopped.BootIntent != nil {
					t.Fatalf("completed boot replayed after exit: %+v", stopped)
				}
			}
			starts := 0
			for _, effect := range fixture.runtime.Actions() {
				if effect.Operation == toolqemu.OperationStart {
					starts++
				}
			}
			if starts != 1 {
				t.Fatalf("QEMU start count = %d, want exactly one", starts)
			}
			trace.export(t, scenario)
		})
	}
}
