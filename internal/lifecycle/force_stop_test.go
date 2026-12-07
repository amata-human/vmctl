// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/state"
)

// Hold the QMP command response and the guest-exit observation independently.
type blockedShutdown struct {
	*waitingControlBackend
	cleaned      string
	commandSent  chan struct{}
	commandReply chan struct{}
	waiting      chan struct{}
}

func (b *blockedShutdown) CleanupExitedRuntime(_ context.Context, m domain.Machine) error {
	b.cleaned = m.Runtime.Generation
	return nil
}

func (b *blockedShutdown) Stop(ctx context.Context, m domain.Machine) error {
	close(b.commandSent)
	select {
	case <-b.commandReply:
	case <-ctx.Done():
		return ctx.Err()
	}
	close(b.waiting)
	wait := invocation.ShutdownWait(ctx)
	<-wait.Done()
	return wait.Err()
}

func TestForceIntentWakesOnlyExitObservation(t *testing.T) {
	for _, test := range []struct {
		name                         string
		restart, beforeReply, exited bool
	}{
		{name: "kill awaiting command response", beforeReply: true},
		{name: "kill awaiting guest"},
		{name: "guest already exited", exited: true},
		{name: "BMC force restart awaiting guest", restart: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, backend, _ := newWaitingControlService(t)
			runtime := &blockedShutdown{waitingControlBackend: backend, commandSent: make(chan struct{}), commandReply: make(chan struct{}), waiting: make(chan struct{})}
			service := NewMachineService(store, nil, runtime, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			graceful := make(chan error, 1)
			go func() { _, err := service.Restart(ctx, "node", false); graceful <- err }()
			waitControlEntered(t, runtime.commandSent)
			if !test.beforeReply {
				close(runtime.commandReply)
				waitControlEntered(t, runtime.waiting)
			}
			if test.exited {
				backend.alive.Store(false)
			}
			other, unwatch := store.WatchShutdown(ctx, "unrelated")
			defer unwatch()
			forced := make(chan error, 1)
			go func() {
				var err error
				if test.restart {
					if err = store.AddPowerOperation(ctx, domain.PowerOperation{ID: "bmc-force", SourceBMCMachineID: "machine-id", TargetMachineID: "machine-id", Action: domain.PowerActionForceRestart, Status: domain.PowerOperationAccepted, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
						forced <- err
						return
					}
					_, err = service.RequestPowerRestart(ctx, "node", true, "original", "bmc-force")
				} else {
					_, err = service.KillAndWait(ctx, "node", nil)
				}
				forced <- err
			}()
			if test.beforeReply {
				for {
					m, err := store.Resolve(ctx, "node")
					if err != nil {
						t.Fatal(err)
					}
					if m.DesiredState == domain.MachineStopped && m.ForceStopID != "" && m.BootIntent == nil {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(time.Millisecond):
					}
				}
				select {
				case err := <-forced:
					t.Fatalf("kill returned during in-flight command: %v", err)
				default:
				}
				if backend.kills.Load() != 0 {
					t.Fatal("forced stop overlapped the in-flight QMP command")
				}
				close(runtime.commandReply)
			}
			if err := waitControlResult(t, forced); err != nil {
				t.Fatal(err)
			}
			if err := waitControlResult(t, graceful); err != nil {
				t.Fatal(err)
			}
			m, err := store.Resolve(ctx, "node")
			if err != nil {
				t.Fatal(err)
			}
			if other.Err() != nil {
				t.Fatal("force request woke an unrelated wait")
			}
			want := domain.MachineStopped
			var starts int32
			if test.restart {
				want = domain.MachineRunning
				starts = 1
			}
			kills := int32(1)
			if test.exited {
				kills = 0
				if runtime.cleaned != "original" {
					t.Fatalf("exited generation cleanup = %q", runtime.cleaned)
				}
			}
			if m.State != want || m.DesiredState != want || m.ForceStopID != "" || m.BootIntent != nil || backend.kills.Load() != kills || backend.starts.Load() != starts {
				t.Fatalf("after force: state=%s desired=%s stop=%q boot=%+v kills=%d starts=%d", m.State, m.DesiredState, m.ForceStopID, m.BootIntent, backend.kills.Load(), backend.starts.Load())
			}
		})
	}
}

func TestForceStopRecoveredAfterClientDisconnect(t *testing.T) {
	store, runtime, service := newWaitingControlService(t)
	release, err := store.ClaimMachineOperation(t.Context(), "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	scheduled := make(chan string, 1)
	result := make(chan error, 1)
	go func() { _, err := service.KillAndWait(ctx, "node", func(id string) { scheduled <- id }); result <- err }()
	id := <-scheduled
	cancel()
	if err := waitControlResult(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("kill error = %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	reopened, err := state.New(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	recovered := NewMachineService(reopened, nil, runtime, nil)
	if err := recovered.RecoverScheduled(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := recovered.RecoverScheduled(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	m, err := reopened.Resolve(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if m.ForceStopID != "" || m.State != domain.MachineStopped || m.LastReconciledAt == nil || runtime.kills.Load() != 1 {
		t.Fatalf("replayed force stop = %+v; kills=%d", m, runtime.kills.Load())
	}
}

func TestForceStopAndRestartFenceOlderAcknowledgements(t *testing.T) {
	store, runtime, service := newWaitingControlService(t)
	ctx := t.Context()
	stop, err := store.RequestForceStop(ctx, "machine-id", "stop")
	if err != nil {
		t.Fatal(err)
	}
	joined, err := store.RequestForceStop(ctx, "machine-id", "again")
	if err != nil || joined != stop {
		t.Fatalf("repeat kill = %q, %v", joined, err)
	}
	op := domain.PowerOperation{ID: "restart", SourceBMCMachineID: "machine-id", TargetMachineID: "machine-id", Action: domain.PowerActionForceRestart, Status: domain.PowerOperationAccepted, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.AddPowerOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RequestPowerRestart(ctx, "node", true, "original", op.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishForceStop(ctx, "machine-id", stop); err == nil || err.Error() != "forced stop changed before completion\n  machine: machine-id" {
		t.Fatalf("stale acknowledgement = %v", err)
	}
	if _, err := service.ApplyForceStop(ctx, "machine-id", stop); err == nil || err.Error() != "forced stop was superseded\n  machine: machine-id" {
		t.Fatalf("stale worker = %v", err)
	}
	m, err := store.Resolve(ctx, "node")
	if err != nil {
		t.Fatal(err)
	}
	if m.BootIntent == nil || m.BootIntent.PowerOperationID != op.ID || m.DesiredState != domain.MachineRunning || m.LastReconciledAt != nil || runtime.kills.Load() != 0 {
		t.Fatalf("stale stop modified restart: %+v", m)
	}
	if _, err := store.RequestForceStop(ctx, "machine-id", "newer-stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RequestPowerRestart(ctx, "node", true, "original", op.ID); err == nil || err.Error() != "BMC power operation no longer owns the machine intent\n  operation: restart\n  machine: machine-id" {
		t.Fatalf("replaying displaced restart = %v", err)
	}
}

func TestBMCForceRestartReservesBootAfterOriginalExits(t *testing.T) {
	store, _, service := newWaitingControlService(t)
	ctx := t.Context()
	op := domain.PowerOperation{ID: "reboot", SourceBMCMachineID: "machine-id", TargetMachineID: "machine-id", Action: domain.PowerActionForceRestart, Status: domain.PowerOperationAccepted, InitialRuntimeGeneration: "original", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.AddPowerOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, "machine-id", func(m *domain.Machine) error { m.State = domain.MachineStopped; m.Runtime = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m, err := service.RequestPowerRestart(ctx, "machine-id", true, "original", op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if m.BootIntent == nil || m.BootIntent.ID != op.ID || m.BootIntent.OriginalGeneration != "original" || m.DesiredState != domain.MachineRunning {
			t.Fatalf("reserved restart = %+v", m)
		}
	}
}

type blockedForceKill struct {
	*waitingControlBackend
	entered, release chan struct{}
}

func (b *blockedForceKill) Kill(ctx context.Context, m domain.Machine) error {
	close(b.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return b.waitingControlBackend.Kill(ctx, m)
	}
}

func TestForceRestartWaitsForInFlightForceStop(t *testing.T) {
	store, backend, _ := newWaitingControlService(t)
	control := &blockedForceKill{backend, make(chan struct{}), make(chan struct{})}
	service := NewMachineService(store, nil, control, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stop, err := store.RequestForceStop(ctx, "machine-id", "stop")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := service.ApplyForceStop(ctx, "machine-id", stop); done <- err }()
	waitControlEntered(t, control.entered)
	op := domain.PowerOperation{ID: "restart", SourceBMCMachineID: "machine-id", TargetMachineID: "machine-id", Action: domain.PowerActionForceRestart, Status: domain.PowerOperationAccepted, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.AddPowerOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	short, stopWait := context.WithTimeout(ctx, 100*time.Millisecond)
	_, err = service.RequestPowerRestart(short, "node", true, "original", op.ID)
	stopWait()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("restart while stop was executing = %v", err)
	}
	close(control.release)
	if err := waitControlResult(t, done); err != nil {
		t.Fatal(err)
	}
	m, err := service.RequestPowerRestart(ctx, "node", true, "original", op.ID)
	if err != nil || m.BootIntent == nil || m.BootIntent.PowerOperationID != op.ID {
		t.Fatalf("restart after stop = %+v, %v", m.BootIntent, err)
	}
}
