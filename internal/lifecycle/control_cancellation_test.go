// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type waitingControlBackend struct {
	fakeBackend
	stopEntered    chan struct{}
	stopOnce       sync.Once
	stopCanceled   chan struct{}
	stopCancelOnce sync.Once
	releaseStop    <-chan struct{}
	alive          atomic.Bool
	starts         atomic.Int32
	kills          atomic.Int32
}

func (b *waitingControlBackend) Stop(ctx context.Context, _ domain.Machine) error {
	b.stopOnce.Do(func() { close(b.stopEntered) })
	<-ctx.Done()
	if b.stopCanceled != nil {
		b.stopCancelOnce.Do(func() { close(b.stopCanceled) })
	}
	if b.releaseStop != nil {
		<-b.releaseStop
	}
	return ctx.Err()
}

type abandonedForceContextKey struct{}

type abandonedForceClaimStore struct {
	*state.Store
	claims         atomic.Int32
	claimEntered   chan struct{}
	cleanupEntered chan struct{}
	allowCleanup   <-chan struct{}
}

func (s *abandonedForceClaimStore) ClaimMachineOperation(ctx context.Context, machineID string) (func() error, error) {
	if ctx.Value(abandonedForceContextKey{}) != nil {
		switch s.claims.Add(1) {
		case 1:
			if s.claimEntered != nil {
				close(s.claimEntered)
			}
		case 2:
			close(s.cleanupEntered)
			if s.allowCleanup != nil {
				<-s.allowCleanup
			}
		}
	}
	return s.Store.ClaimMachineOperation(ctx, machineID)
}

func (b *waitingControlBackend) Kill(context.Context, domain.Machine) error {
	b.kills.Add(1)
	b.alive.Store(false)
	return nil
}

func (b *waitingControlBackend) Start(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	b.starts.Add(1)
	b.alive.Store(true)
	return &domain.Runtime{Generation: "replacement", Phase: domain.RuntimeRunning, QMPPath: "/replacement/qmp", Accelerator: options.Accelerator}, nil
}

func (b *waitingControlBackend) RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error) {
	if !b.alive.Load() {
		return domain.ProcessIdentity{}, false, nil
	}
	return domain.ProcessIdentity{PID: 4141, StartTime: 72, HostBootID: "host-boot"}, true, nil
}

func (b *waitingControlBackend) Alive(context.Context, domain.Machine) (bool, error) {
	return b.alive.Load(), nil
}

func newWaitingControlService(t *testing.T) (*state.Store, *waitingControlBackend, MachineService) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning,
		BootSetting: testNetworkSetting(true),
		Runtime:     &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, QMPPath: "/original/qmp", PID: 4141, ProcessStartTime: 72, HostBootID: "host-boot"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &waitingControlBackend{stopEntered: make(chan struct{})}
	runtime.alive.Store(true)
	return store, runtime, NewMachineService(store, nil, runtime, nil)
}

func waitControlResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("machine control operation did not finish promptly")
		return nil
	}
}

func waitControlEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("graceful shutdown did not begin")
	}
}

func TestDisconnectedRestartRetainsAcceptedIntent(t *testing.T) {
	store, runtime, service := newWaitingControlService(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(context.Canceled) })
	done := make(chan error, 1)
	go func() {
		_, err := service.Restart(ctx, "node", false)
		done <- err
	}()
	waitControlEntered(t, runtime.stopEntered)
	cancel(invocation.ErrClientDisconnected)
	if err := waitControlResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restart error = %v, want cancellation", err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || !testPendingNetwork(machine) || machine.Runtime.Phase != domain.RuntimeCleaning {
		t.Fatalf("disconnect lost accepted restart: %#v", machine)
	}
	// Once the original guest exits, background recovery must still launch the reservation.
	runtime.alive.Store(false)
	if _, err := store.Update(t.Context(), machine.ID, func(m *domain.Machine) error { m.State = domain.MachineStopped; m.Runtime = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	completed, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.BootIntent != nil || completed.State != domain.MachineRunning || runtime.starts.Load() != 1 {
		t.Fatalf("accepted restart not completed: %#v", completed)
	}
}

func TestForceControlPreemptsGracefulRestartAndPreservesRequestedOutcome(t *testing.T) {
	for _, forceRestart := range []bool{false, true} {
		name := "kill"
		if forceRestart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			store, runtime, service := newWaitingControlService(t)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			graceful := make(chan error, 1)
			go func() {
				_, err := service.Restart(ctx, "node", false)
				graceful <- err
			}()
			waitControlEntered(t, runtime.stopEntered)
			forced := make(chan error, 1)
			go func() {
				var err error
				if forceRestart {
					_, err = service.Restart(t.Context(), "machine-id", true)
				} else {
					_, err = service.Kill(t.Context(), "machine-id")
				}
				forced <- err
			}()
			if err := waitControlResult(t, forced); err != nil {
				t.Fatal(err)
			}
			if err := waitControlResult(t, graceful); !errors.Is(err, context.Canceled) {
				t.Fatalf("graceful restart error = %v, want cancellation", err)
			}
			if _, err := service.ReconcileRestart(t.Context(), "node"); err != nil {
				t.Fatal(err)
			}
			machine, err := store.Resolve(t.Context(), "node")
			if err != nil {
				t.Fatal(err)
			}
			wantState, wantStarts := domain.MachineStopped, int32(0)
			if forceRestart {
				wantState, wantStarts = domain.MachineRunning, 1
			}
			if machine.State != wantState || machine.BootIntent != nil || runtime.starts.Load() != wantStarts || runtime.kills.Load() != 1 {
				t.Fatalf("force result = %#v; starts=%d kills=%d", machine, runtime.starts.Load(), runtime.kills.Load())
			}
		})
	}
}

func TestDisconnectedForceWaiterRetainsPreviouslyAcceptedControl(t *testing.T) {
	for _, test := range []struct {
		name                                  string
		forceRestart, gracefulRestart, frozen bool
	}{
		{name: "kill after restart", gracefulRestart: true},
		{name: "restart after restart", gracefulRestart: true, forceRestart: true},
		{name: "kill after stop"},
		{name: "restart after stop", forceRestart: true},
		{name: "kill after frozen restart", gracefulRestart: true, frozen: true},
		{name: "restart after frozen restart", gracefulRestart: true, forceRestart: true, frozen: true},
		{name: "kill after frozen stop", frozen: true},
		{name: "restart after frozen stop", forceRestart: true, frozen: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, runtime, _ := newWaitingControlService(t)
			if test.frozen {
				if _, err := store.Update(t.Context(), "node", func(machine *domain.Machine) error { machine.State = domain.MachineFrozen; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			releaseStop := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseStop) }) }
			t.Cleanup(release)
			runtime.releaseStop = releaseStop
			runtime.stopCanceled = make(chan struct{})
			claims := &abandonedForceClaimStore{Store: store, cleanupEntered: make(chan struct{})}
			service := NewMachineService(claims, nil, runtime, nil)
			graceful := make(chan error, 1)
			go func() {
				var err error
				if test.gracefulRestart {
					_, err = service.Restart(t.Context(), "node", false)
				} else {
					_, err = service.Stop(t.Context(), "node")
				}
				graceful <- err
			}()
			waitControlEntered(t, runtime.stopEntered)
			ctx, cancel := context.WithCancelCause(context.WithValue(t.Context(), abandonedForceContextKey{}, true))
			t.Cleanup(func() { cancel(context.Canceled) })
			forced := make(chan error, 1)
			go func() {
				var err error
				if test.forceRestart {
					_, err = service.Restart(ctx, "node", true)
				} else {
					_, err = service.Kill(ctx, "node")
				}
				forced <- err
			}()
			waitControlEntered(t, runtime.stopCanceled)
			cancel(invocation.ErrClientDisconnected)
			release()
			if err := waitControlResult(t, graceful); !errors.Is(err, context.Canceled) {
				t.Fatalf("graceful error = %v", err)
			}
			if err := waitControlResult(t, forced); !errors.Is(err, context.Canceled) {
				t.Fatalf("force error = %v", err)
			}
			machine, err := store.Resolve(t.Context(), "node")
			if err != nil {
				t.Fatal(err)
			}
			if (machine.BootIntent != nil) != test.gracefulRestart || !testPendingNetwork(machine) || machine.Runtime == nil {
				t.Fatalf("disconnected unaccepted force changed prior intent: %#v", machine)
			}
			if claims.claims.Load() != 1 || runtime.starts.Load() != 0 || runtime.kills.Load() != 0 {
				t.Fatal("disconnected force applied effects or attempted intent cleanup")
			}

		})
	}
}

func TestDisconnectedForceWaiterDoesNotClearNewerAcknowledgedRestart(t *testing.T) {
	store, runtime, _ := newWaitingControlService(t)
	releaseStop := make(chan struct{})
	allowCleanup := make(chan struct{})
	var stopOnce, cleanupOnce sync.Once
	release := func() { stopOnce.Do(func() { close(releaseStop) }) }
	allow := func() { cleanupOnce.Do(func() { close(allowCleanup) }) }
	t.Cleanup(release)
	t.Cleanup(allow)
	runtime.releaseStop = releaseStop
	runtime.stopCanceled = make(chan struct{})
	claims := &abandonedForceClaimStore{Store: store, cleanupEntered: make(chan struct{}), allowCleanup: allowCleanup}
	service := NewMachineService(claims, nil, runtime, nil)
	graceful := make(chan error, 1)
	go func() { _, err := service.Restart(t.Context(), "node", false); graceful <- err }()
	waitControlEntered(t, runtime.stopEntered)
	ctx, cancel := context.WithCancelCause(context.WithValue(t.Context(), abandonedForceContextKey{}, true))
	t.Cleanup(func() { cancel(context.Canceled) })
	forced := make(chan error, 1)
	go func() { _, err := service.Kill(ctx, "node"); forced <- err }()
	waitControlEntered(t, runtime.stopCanceled)
	cancel(invocation.ErrClientDisconnected)
	release()
	if err := waitControlResult(t, graceful); !errors.Is(err, context.Canceled) {
		t.Fatalf("graceful error = %v", err)
	}
	if _, err := service.RequestRestart(t.Context(), "node", true); err != nil {
		t.Fatal(err)
	}
	allow()
	if err := waitControlResult(t, forced); !errors.Is(err, context.Canceled) {
		t.Fatalf("force error = %v", err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || !machine.BootIntent.Force || machine.BootIntent.Option.Source != domain.BootNetwork {
		t.Fatalf("older canceled force cleared newer acknowledged intent: %#v", machine)
	}
}

func TestDisconnectedForceWaiterPreservesIntentWhenItPreemptedNoWork(t *testing.T) {
	store, runtime, service := newWaitingControlService(t)
	if _, err := service.RequestRestart(t.Context(), "node", false); err != nil {
		t.Fatal(err)
	}
	release, err := store.ClaimMachineOperation(t.Context(), "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	claims := &abandonedForceClaimStore{Store: store, claimEntered: make(chan struct{}), cleanupEntered: make(chan struct{})}
	service = NewMachineService(claims, nil, runtime, nil)
	ctx, cancel := context.WithCancelCause(context.WithValue(t.Context(), abandonedForceContextKey{}, true))
	t.Cleanup(func() { cancel(context.Canceled) })
	done := make(chan error, 1)
	go func() { _, err := service.Kill(ctx, "node"); done <- err }()
	waitControlEntered(t, claims.claimEntered)
	cancel(invocation.ErrClientDisconnected)
	if err := waitControlResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("force error = %v", err)
	}
	if claims.claims.Load() != 1 {
		t.Fatalf("unpreempted force attempted cleanup: claims=%d", claims.claims.Load())
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || machine.BootIntent.Force || machine.BootIntent.Option.Source != domain.BootNetwork || machine.Runtime.Phase != domain.RuntimeRunning {
		t.Fatalf("unpreempted force changed acknowledged intent: %#v", machine)
	}
}

func TestDisconnectedForceWaiterDoesNotWaitForCleanup(t *testing.T) {
	store, runtime, _ := newWaitingControlService(t)
	releaseStop := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseStop) }) }
	t.Cleanup(release)
	runtime.releaseStop = releaseStop
	runtime.stopCanceled = make(chan struct{})
	claims := &abandonedForceClaimStore{Store: store, cleanupEntered: make(chan struct{})}
	config := vmdconfig.Default()
	config.FinalizationTimeout = 25 * time.Millisecond
	service := NewMachineService(claims, nil, runtime, nil, config)
	graceful := make(chan error, 1)
	go func() { _, err := service.Restart(t.Context(), "node", false); graceful <- err }()
	waitControlEntered(t, runtime.stopEntered)
	ctx, cancel := context.WithCancelCause(context.WithValue(t.Context(), abandonedForceContextKey{}, true))
	t.Cleanup(func() { cancel(context.Canceled) })
	forced := make(chan error, 1)
	go func() { _, err := service.Kill(ctx, "node"); forced <- err }()
	waitControlEntered(t, runtime.stopCanceled)
	cancel(invocation.ErrClientDisconnected)
	if err := waitControlResult(t, forced); !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("force error = %v, want client cancellation with bounded claim-cleanup failure", err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || machine.Runtime.Phase != domain.RuntimeCleaning {
		t.Fatalf("timed-out cleanup mutated state without its claim: %#v", machine)
	}
	release()
	if err := waitControlResult(t, graceful); !errors.Is(err, context.Canceled) {
		t.Fatalf("graceful error = %v", err)
	}
}

func TestDisconnectDoesNotCancelAcknowledgedRestartIntent(t *testing.T) {
	store, runtime, service := newWaitingControlService(t)
	if _, err := service.RequestRestart(t.Context(), "node", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(context.Canceled) })
	done := make(chan error, 1)
	go func() {
		_, err := service.Restart(ctx, "node", false)
		done <- err
	}()
	waitControlEntered(t, runtime.stopEntered)
	cancel(invocation.ErrClientDisconnected)
	if err := waitControlResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restart error = %v, want cancellation", err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || machine.BootIntent.Option.Source != domain.BootNetwork {
		t.Fatalf("acknowledged restart intent was lost: %#v", machine)
	}
}

func TestKillClearsRestartThatAlreadyStoppedItsOriginalRuntime(t *testing.T) {
	store, _, service := newWaitingControlService(t)
	if _, err := store.Update(t.Context(), "node", func(machine *domain.Machine) error {
		machine.State = domain.MachineStopped
		machine.Runtime = nil
		machine.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}
		machine.BootSetting = testNetworkSetting(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	machine, err := service.Kill(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent != nil || machine.State != domain.MachineStopped || !testPendingNetwork(machine) {
		t.Fatalf("kill result = %#v, want stopped without pending restart", machine)
	}
}

func TestForceRestartPreemptsGracefulStop(t *testing.T) {
	_, runtime, service := newWaitingControlService(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	stopped := make(chan error, 1)
	go func() {
		_, err := service.Stop(ctx, "node")
		stopped <- err
	}()
	waitControlEntered(t, runtime.stopEntered)
	restarted := make(chan error, 1)
	go func() {
		_, err := service.Restart(t.Context(), "node", true)
		restarted <- err
	}()
	if err := waitControlResult(t, restarted); err != nil {
		t.Fatal(err)
	}
	if err := waitControlResult(t, stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop error = %v, want cancellation", err)
	}
	if runtime.kills.Load() != 1 || runtime.starts.Load() != 1 {
		t.Fatalf("force restart effects: kills=%d starts=%d", runtime.kills.Load(), runtime.starts.Load())
	}
}

func TestDisconnectedRestartBeforeClaimLeavesOriginalIntentUntouched(t *testing.T) {
	store, runtime, service := newWaitingControlService(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(invocation.ErrClientDisconnected)
	if _, err := service.Restart(ctx, "node", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restart error = %v, want cancellation", err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent != nil || machine.Runtime.Phase != domain.RuntimeRunning || !testPendingNetwork(machine) || runtime.kills.Load() != 0 || runtime.starts.Load() != 0 {
		t.Fatalf("disconnected restart changed original machine: %#v", machine)
	}
}

func TestDisconnectedGracefulControlRetainsResumedFrozenGuest(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "stop"
		if restart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			store, runtime, service := newWaitingControlService(t)
			if _, err := store.Update(t.Context(), "node", func(machine *domain.Machine) error {
				machine.State = domain.MachineFrozen
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancel(context.Canceled) })
			done := make(chan error, 1)
			go func() {
				var err error
				if restart {
					_, err = service.Restart(ctx, "node", false)
				} else {
					_, err = service.Stop(ctx, "node")
				}
				done <- err
			}()
			waitControlEntered(t, runtime.stopEntered)
			cancel(invocation.ErrClientDisconnected)
			if err := waitControlResult(t, done); !errors.Is(err, context.Canceled) {
				t.Fatalf("graceful control error = %v, want cancellation", err)
			}
			machine, err := store.Resolve(t.Context(), "node")
			if err != nil {
				t.Fatal(err)
			}
			if machine.State != domain.MachineRunning || machine.Runtime.Phase != domain.RuntimeRunning || (machine.BootIntent != nil) != restart {
				t.Fatalf("resumed original guest state = %#v, want running without pending restart", machine)
			}
		})
	}
}
