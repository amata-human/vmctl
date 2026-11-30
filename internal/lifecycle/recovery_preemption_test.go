// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestRecoveryYieldsToForcedRestartWithoutFailingCatalogScan(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		name := "force waiting"
		if claimed {
			name = "force claimed"
		}
		t.Run(name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			machine := domain.Machine{ID: "target", Name: "target", State: domain.MachineStopped,
				BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootPersistent, Force: true, Option: domain.BootOption{Source: domain.BootDisk}},
				Runtime:    &domain.Runtime{Generation: "reserved-generation", Phase: domain.RuntimeLaunching, PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			forceCtx, done, err := store.MachineControlContext(t.Context(), machine.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(done)
			if claimed {
				release, err := store.ClaimMachineOperation(forceCtx, machine.ID)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := release(); err != nil {
						t.Error(err)
					}
				})
			}
			provider := &durableBootBackend{execution: backend.BootPaused}
			service := NewMachineService(store, nil, provider, nil)
			// Every foreground shell/copy command performs this catalog scan.
			// Another machine's active force request must not cancel that command.
			if err := service.RecoverAll(t.Context()); err != nil {
				t.Fatalf("forced restart failed an unrelated catalog scan: %v", err)
			}
			if err := service.Recover(t.Context(), machine.ID); err != nil {
				t.Fatalf("exact recovery did not yield to the force owner: %v", err)
			}
			saved, err := store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.BootIntent == nil || saved.BootIntent.ID != "accepted" || saved.Runtime == nil || saved.Runtime.Generation != "reserved-generation" || provider.starts != 0 || provider.resumes != 0 || provider.kills != 0 {
				t.Fatalf("recovery changed the force owner's runtime: %+v", saved)
			}
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if err := service.RecoverAll(canceled); !errors.Is(err, context.Canceled) {
				t.Fatalf("caller cancellation was hidden: %v", err)
			}
		})
	}
}

type recoveryReleaseFailureStore struct {
	*state.Store
	failure error
}

func (s recoveryReleaseFailureStore) TryClaimMachineOperation(ctx context.Context, id string) (func() error, bool, error) {
	release, acquired, err := s.Store.TryClaimMachineOperation(ctx, id)
	if err != nil || !acquired {
		return release, acquired, err
	}
	return func() error { return errors.Join(release(), s.failure) }, true, nil
}

func TestRecoveryInterruptedDuringShutdownDistinguishesForceFromCallerCancellation(t *testing.T) {
	releaseFailure := errors.New("claim release failed")
	for _, test := range []struct {
		name        string
		cause       error
		failRelease bool
	}{
		{name: "force", cause: invocation.ErrOperationPreempted},
		{name: "caller cancellation", cause: context.Canceled},
		{name: "client disconnection", cause: invocation.ErrClientDisconnected},
		{name: "force with failed claim release", cause: invocation.ErrOperationPreempted, failRelease: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, runtime, service := newWaitingControlService(t)
			if test.failRelease {
				service = NewMachineService(recoveryReleaseFailureStore{Store: store, failure: releaseFailure}, nil, runtime, nil)
			}
			if _, err := service.RequestRestart(t.Context(), "node", false); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancel(context.Canceled) })
			result := make(chan error, 1)
			go func() { result <- service.RecoverAll(ctx) }()
			waitControlEntered(t, runtime.stopEntered)
			if test.cause == invocation.ErrOperationPreempted {
				_, done, err := store.MachineControlContext(t.Context(), "machine-id", true)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(done)
			} else {
				cancel(test.cause)
			}
			err := waitControlResult(t, result)
			if test.failRelease {
				if !errors.Is(err, releaseFailure) {
					t.Fatalf("claim release failure was hidden: %v", err)
				}
			} else if test.cause == invocation.ErrOperationPreempted {
				if err != nil {
					t.Fatalf("recovery did not yield to force: %v", err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("caller cancellation was hidden: %v", err)
			}
			machine, err := store.Resolve(t.Context(), "node")
			if err != nil {
				t.Fatal(err)
			}
			if machine.BootIntent == nil || machine.Runtime == nil || machine.Runtime.Generation != "original" || runtime.starts.Load() != 0 || runtime.kills.Load() != 0 {
				t.Fatalf("interrupted recovery changed the accepted restart: %+v", machine)
			}
		})
	}
}
