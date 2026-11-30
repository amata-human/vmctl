// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestEnsureDeviceOnPreservesRunningAndPaused(t *testing.T) {
	for _, power := range []domain.MachineState{domain.MachineRunning, domain.MachineFrozen} {
		t.Run(string(power), func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			m := domain.Machine{ID: "chip", Name: "chip", State: power}
			if err := store.Add(t.Context(), m); err != nil {
				t.Fatal(err)
			}
			// A nil backend makes any accidental start or unpause fail immediately.
			s := NewMachineService(store, nil, nil, nil)
			authorized := false
			got, err := s.EnsureDeviceOn(t.Context(), m.ID, func(context.Context) error { authorized = true; return nil })
			if err != nil || got.State != power || !authorized {
				t.Fatalf("got=%+v authorized=%v error=%v", got, authorized, err)
			}
			revoked := errors.New("revoked")
			if _, err := s.EnsureDeviceOn(t.Context(), m.ID, func(context.Context) error { return revoked }); !errors.Is(err, revoked) {
				t.Fatalf("revocation=%v", err)
			}
		})
	}
}

func TestDeviceResetUsesManagedRestartAndRechecksAuthorization(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{ID: "chip", Name: "chip", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, QMPPath: "/qmp"}}); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	revoked := errors.New("revoked")
	if _, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return revoked }, "reset", nil); !errors.Is(err, revoked) {
		t.Fatal(err)
	}
	if len(runtime.commands) != 0 {
		t.Fatalf("unauthorized mutation: %v", runtime.commands)
	}
	machine, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return nil }, "reset", nil)
	if err != nil || machine.State != domain.MachineRunning || join(runtime.commands) != "kill,start" {
		t.Fatalf("reset=%+v commands=%v error=%v", machine, runtime.commands, err)
	}
}

type deviceObservedBackend struct {
	fakeBackend
	observation backend.BootObservation
	err         error
}

func (b *deviceObservedBackend) ObserveBoot(context.Context, domain.Machine) (backend.BootObservation, error) {
	return b.observation, b.err
}
func (b *deviceObservedBackend) ResumeBoot(context.Context, domain.Machine, backend.StartOptions, func(context.Context) error) error {
	return errors.New("unexpected resume")
}

type stalledDeviceObservation struct{ deviceObservedBackend }

func (b *stalledDeviceObservation) ObserveBoot(ctx context.Context, _ domain.Machine) (backend.BootObservation, error) {
	if _, ok := ctx.Deadline(); !ok {
		return backend.BootObservation{}, errors.New("device observation has no deadline")
	}
	<-ctx.Done()
	return backend.BootObservation{}, ctx.Err()
}

func TestStalledDeviceObservationReleasesMachineForPowerControl(t *testing.T) {
	for _, action := range []string{"console", "observe_state"} {
		t.Run(action, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			machine := domain.Machine{ID: "chip", Name: "chip", State: domain.MachineRunning,
				Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, QMPPath: "/qmp"}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			config := vmdconfig.Default()
			config.RuntimeObservationTimeout = 20 * time.Millisecond
			runtime := &stalledDeviceObservation{}
			service := NewMachineService(store, nil, runtime, nil, config)
			// Device IPC has a connection lifetime, not a per-request deadline.
			_, err := service.UseDeviceMachine(context.Background(), "chip", func(context.Context) error { return nil }, action,
				func(context.Context, domain.Machine) error { return errors.New("unobserved state was published") })
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("stalled observation = %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			stopped, err := service.Kill(ctx, "chip")
			if err != nil || stopped.State != domain.MachineStopped || join(runtime.commands) != "kill" {
				t.Fatalf("power control after stalled observation: state=%s commands=%v error=%v", stopped.State, runtime.commands, err)
			}
		})
	}
}

func TestDeviceStateUsesRuntimeObservationAndPreservesFailures(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{ID: "chip", Name: "chip", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning}}); err != nil {
		t.Fatal(err)
	}
	runtime := &deviceObservedBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	for _, test := range []struct {
		observed string
		want     domain.MachineState
	}{{backend.BootAbsent, domain.MachineStopped}, {backend.BootPaused, domain.MachineFrozen}, {backend.BootExecuting, domain.MachineRunning}} {
		runtime.observation.State = test.observed
		_, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return nil }, "observe_state", func(_ context.Context, m domain.Machine) error {
			if m.State != test.want {
				t.Fatalf("observed=%s snapshot=%s", test.observed, m.State)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	cause := errors.New("QMP unavailable")
	runtime.err = cause
	called := false
	if _, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return nil }, "observe_state", func(context.Context, domain.Machine) error { called = true; return nil }); !errors.Is(err, cause) || called {
		t.Fatalf("observation failure was hidden: %v", err)
	}
}

func TestDevicePowerOffUsesManagedKillAndRechecksAuthorization(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{ID: "chip", Name: "chip", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, QMPPath: "/qmp"}}); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	revoked := errors.New("revoked")
	if _, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return revoked }, "power_off", nil); !errors.Is(err, revoked) {
		t.Fatal(err)
	}
	if len(runtime.commands) != 0 {
		t.Fatalf("unauthorized mutation: %v", runtime.commands)
	}
	machine, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return nil }, "power_off", nil)
	if err != nil || machine.State != domain.MachineStopped || machine.Runtime != nil || join(runtime.commands) != "kill" {
		t.Fatalf("power off=%+v commands=%v error=%v", machine, runtime.commands, err)
	}
	// Boot retry powers off a chip that the preceding rejected upload already
	// stopped. Recheck authority but do not ask the backend to kill it again.
	authorized := false
	machine, err = service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { authorized = true; return nil }, "power_off", nil)
	if err != nil || !authorized || machine.State != domain.MachineStopped || join(runtime.commands) != "kill" {
		t.Fatalf("repeated power off=%+v authorized=%v commands=%v error=%v", machine, authorized, runtime.commands, err)
	}
	if _, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return revoked }, "power_off", nil); !errors.Is(err, revoked) {
		t.Fatalf("already-off target bypassed authorization: %v", err)
	}
}

func TestDevicePowerMutationRejectsAcceptedBoot(t *testing.T) {
	for _, action := range []string{"reset", "power_off"} {
		t.Run(action, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := store.Add(t.Context(), domain.Machine{ID: "chip", Name: "chip", State: domain.MachineStopped, BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}}}); err != nil {
				t.Fatal(err)
			}
			service := NewMachineService(store, nil, nil, nil)
			_, err := service.UseDeviceMachine(t.Context(), "chip", func(context.Context) error { return nil }, action, nil)
			want := "device power control conflicts with a machine transition\n  operation: " + action
			if err == nil || err.Error() != want {
				t.Fatalf("error=%v", err)
			}
		})
	}
}
