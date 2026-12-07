// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func reviewPowerBroker(t *testing.T) (*PowerBroker, *state.Store, resolvedPowerBinding) {
	t.Helper()
	directory := t.TempDir()
	store := state.MustNew(directory)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineRunning,
		Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning}}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	broker := &PowerBroker{Registry: fixedStateRegistry{directories: []string{directory}},
		Executor:         &recordingPowerExecutor{machines: map[string]domain.Machine{bmc.ID: bmc, target.ID: target}},
		RequestReconcile: func(string, vmdconfig.VMDConfig, string) {},
		NewID:            func() (string, error) { return "operation-id", nil },
	}
	t.Cleanup(broker.StopWorkers)
	resolved, err := broker.resolveBinding(t.Context(), bmc.VsockCID)
	if err != nil {
		t.Fatal(err)
	}
	return broker, store, resolved
}

func TestPowerRestartReservesBootSelectionBeforeAcknowledgement(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	// Delay worker dispatch deterministically past both acknowledgement and the
	// caller restoring its persistent selection, as a Redfish BMC does.
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.SetBootDevice(t.Context(), 88, "network"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SetBootDevice(t.Context(), 88, "disk"); err != nil {
		t.Fatal(err)
	}
	machine, err := store.Resolve(t.Context(), resolved.Binding.TargetMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || machine.BootIntent.Option.Source != domain.BootNetwork || testPendingNetwork(machine) {
		t.Fatalf("acknowledged restart lost its reserved network selection: %#v", machine)
	}
}

func TestPowerWorkerDoesNotReplayTerminalSnapshot(t *testing.T) {
	for _, status := range []domain.PowerOperationStatus{domain.PowerOperationSucceeded, domain.PowerOperationSuperseded, domain.PowerOperationFailed} {
		t.Run(string(status), func(t *testing.T) {
			broker, store, resolved := reviewPowerBroker(t)
			operation := domain.PowerOperation{ID: "old", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id", Action: domain.PowerActionForceOff, Status: domain.PowerOperationAccepted, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			if err := store.AddPowerOperation(t.Context(), operation); err != nil {
				t.Fatal(err)
			}
			switch status {
			case domain.PowerOperationSucceeded:
				if err := store.CompletePowerOperation(t.Context(), operation.ID, formatPowerOperationTime(time.Now())); err != nil {
					t.Fatal(err)
				}
			case domain.PowerOperationFailed:
				if err := store.FailPowerOperation(t.Context(), operation.ID, "failed", "failed", "", formatPowerOperationTime(time.Now())); err != nil {
					t.Fatal(err)
				}
			case domain.PowerOperationSuperseded:
				replacement := operation
				replacement.ID = "replacement"
				if err := store.ReplacePowerOperation(t.Context(), operation.ID, replacement); err != nil {
					t.Fatal(err)
				}
			}
			// Query may have read this active snapshot before terminalization.
			broker.runWorker(t.Context(), resolved, operation, false)
			if actions := broker.Executor.(*recordingPowerExecutor).actions; len(actions) != 0 {
				t.Fatalf("replayed terminal operation: %v", actions)
			}
		})
	}
}

func TestPowerRecoveryDoesNotRestartCompletedReplacement(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(machine *domain.Machine) error {
		machine.BootIntent = nil
		machine.Runtime.Generation = "replacement"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate a daemon dying after launch, before the operation's completion
	// checkpoint. Recovery must observe the new runtime rather than reboot it.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker.runWorker(ctx, resolved, operation, false)
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent != nil {
		t.Fatal("recovery scheduled a second reboot")
	}
	completed, err := store.PowerOperation(t.Context(), operation.ID)
	if err != nil || completed.Status != domain.PowerOperationSucceeded {
		t.Fatalf("completion = %#v, %v", completed, err)
	}
}

func TestPowerRecoveryExecutesAcceptedOperationWithoutClient(t *testing.T) {
	broker, store, _ := reviewPowerBroker(t)
	operation := domain.PowerOperation{ID: "accepted", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id", Action: domain.PowerActionForceOff, Status: domain.PowerOperationAccepted, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.AddPowerOperation(t.Context(), operation); err != nil {
		t.Fatal(err)
	}
	applied := make(chan string, 1)
	broker.Executor.(*recordingPowerExecutor).applied = applied
	if err := broker.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case action := <-applied:
		if action != "target-id:ForceOff" {
			t.Fatalf("recovered %s", action)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("accepted operation needs a client query to resume")
	}
}

func TestFailedPowerRequestPreservesAcceptedBoot(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.SetBootDevice(t.Context(), 88, "network"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.failOperation(t.Context(), resolved, operation, "graceful_shutdown_timeout", "target did not complete graceful shutdown before the deadline", domain.PowerActionForceRestart); err != nil {
		t.Fatal(err)
	}
	failed, err := store.PowerOperation(t.Context(), operation.ID)
	if err != nil || failed.Status != domain.PowerOperationFailed {
		t.Fatalf("failure = %#v, %v", failed, err)
	}
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || !testPendingNetwork(machine) || machine.BootIntent.Option.Source != domain.BootNetwork {
		t.Fatalf("failed request lost accepted boot: %#v", machine)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error { m.State = domain.MachineStopped; m.Runtime = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	late, err := store.Resolve(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if late.BootIntent == nil || late.BootIntent.ID != machine.BootIntent.ID {
		t.Fatal("late shutdown erased the reservation")
	}
}

func TestPowerRestartOutlivesSingleReconciliationPass(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	resolved.Config.ReconciliationTimeout = 10 * time.Millisecond
	done := make(chan struct{})
	go func() { defer close(done); broker.runWorker(t.Context(), resolved, operation, false) }()
	// Model a legitimate shutdown taking longer than one reconciliation pass.
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error { m.BootIntent = nil; m.Runtime.Generation = "replacement"; return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("restart did not finish")
	}
	completed, err := store.PowerOperation(t.Context(), operation.ID)
	if err != nil || completed.Status != domain.PowerOperationSucceeded {
		t.Fatalf("legitimate restart = %#v, %v", completed, err)
	}
}

func TestPowerRestartRetainsPhaseDeadlineAcrossRecovery(t *testing.T) {
	for _, phase := range []string{"waiting_shutdown", "waiting_boot"} {
		t.Run(phase, func(t *testing.T) {
			broker, store, resolved := reviewPowerBroker(t)
			broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
			if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
				t.Fatal(err)
			}
			past := time.Now().Add(-6 * time.Minute)
			operation, err := store.SetPowerOperationPhase(t.Context(), "operation-id", phase, formatPowerOperationTime(past))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error {
				if phase == "waiting_boot" {
					m.State = domain.MachineStopped
					m.Runtime = nil
				} else {
					m.Runtime.Phase = domain.RuntimeCleaning
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err = broker.waitForRestart(ctx, resolved, operation)
			code, _, _ := powerFailure(err, operation.Action)
			want := "graceful_shutdown_timeout"
			if phase == "waiting_boot" {
				want = "restart_boot_timeout"
			}
			if code != want {
				t.Fatalf("phase %s code=%s error=%v", phase, code, err)
			}
		})
	}
}

func TestPowerForceOffAlreadyStoppedIsSuccessful(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error { m.State = domain.MachineStopped; m.Runtime = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := broker.executePowerAction(t.Context(), resolved, domain.PowerActionForceOff); err != nil {
		t.Fatal(err)
	}
	if actions := broker.Executor.(*recordingPowerExecutor).actions; len(actions) != 0 {
		t.Fatalf("already stopped target sent to Kill: %v", actions)
	}
}

func TestPowerRecoveryRestoresSupersedingForcedPolicy(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	broker.NewID = func() (string, error) { return "force-id", nil }
	operation, _, _, err := broker.submitOperation(t.Context(), resolved, domain.PowerActionForceRestart)
	if err != nil {
		t.Fatal(err)
	}
	// Crash after replacement commits, before its lifecycle policy is updated.
	if err := broker.resumeOperationRestart(t.Context(), resolved, operation); err != nil {
		t.Fatal(err)
	}
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil || machine.BootIntent == nil || !machine.BootIntent.Force {
		t.Fatalf("recovered force policy = %#v, %v", machine.BootIntent, err)
	}
}

func TestPowerRestartDoesNotSucceedOnOriginalRuntime(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error { m.BootIntent = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := broker.waitForRestart(t.Context(), resolved, operation); err == nil {
		t.Fatal("reported a reboot without a replacement runtime")
	}
}

func TestFailedPowerRestartPreservesNewerCLIIntent(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error {
		m.State = domain.MachineStopped
		m.Runtime = &domain.Runtime{Generation: "new-cli-launch", Phase: domain.RuntimeLaunching}
		m.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}, Force: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := broker.failOperation(t.Context(), resolved, operation, "timeout", "timeout", ""); err != nil {
		t.Fatal(err)
	}
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil || machine.BootIntent == nil || machine.BootIntent.PowerOperationID != "" || machine.BootIntent.Option.Source != domain.BootNetwork {
		t.Fatalf("newer intent changed: %#v, %v", machine.BootIntent, err)
	}
}

func TestPowerRecoveryTerminalizesExpiredAction(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	operation := domain.PowerOperation{ID: "expired", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id", Action: domain.PowerActionForceOff, Status: domain.PowerOperationAccepted, CreatedAt: time.Now().Add(-24 * time.Hour), UpdatedAt: time.Now().Add(-24 * time.Hour)}
	if err := store.AddPowerOperation(t.Context(), operation); err != nil {
		t.Fatal(err)
	}
	broker.runWorker(t.Context(), resolved, operation, false)
	failed, err := store.PowerOperation(t.Context(), operation.ID)
	if err != nil || failed.Status != domain.PowerOperationFailed {
		t.Fatalf("expired operation = %#v, %v", failed, err)
	}
}

func TestPowerPhysicalReconciliationOutlivesMaintenanceBudget(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	resolved.Config.ReconciliationTimeout = 10 * time.Millisecond
	physical := make(chan error, 1)
	background := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
		return reconcile.StartupRuntime{ReconcileMachine: func(ctx context.Context, _ string) error {
			timer := time.NewTimer(100 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				physical <- ctx.Err()
				return ctx.Err()
			case <-timer.C:
			}
			_, err := store.Update(ctx, "target-id", func(m *domain.Machine) error { m.BootIntent = nil; m.Runtime.Generation = "replacement"; return nil })
			physical <- err
			return err
		}}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backgroundDone := make(chan error, 1)
	go func() { backgroundDone <- background.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-backgroundDone; err != nil {
			t.Error(err)
		}
	})
	broker.RequestReconcile = background.RequestMachine
	workerCtx, stopWorker := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopWorker()
	broker.runWorker(workerCtx, resolved, operation, false)
	select {
	case err := <-physical:
		if err != nil {
			t.Fatalf("physical reconciliation cut short: %v", err)
		}
	default:
		t.Fatal("physical reconciliation did not run")
	}
}

func TestPowerBootTimeoutPreservesIntentWithoutManualRecoveryAdvice(t *testing.T) {
	for _, unresolved := range []bool{false, true} {
		t.Run(fmt.Sprint(unresolved), func(t *testing.T) {
			broker, store, resolved := reviewPowerBroker(t)
			broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
			if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err != nil {
				t.Fatal(err)
			}
			operation, err := store.ActivePowerOperation(t.Context(), "target-id")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error {
				m.State = domain.MachineStopped
				m.Runtime = nil
				if unresolved {
					m.Runtime = &domain.Runtime{Generation: "failed-launch", Phase: domain.RuntimeLaunching}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := broker.failOperation(t.Context(), resolved, operation, "restart_boot_timeout", "target did not boot before the deadline", domain.PowerActionForceRestart); err != nil {
				t.Fatal(err)
			}
			failed, err := store.PowerOperation(t.Context(), operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			if failed.RecommendedAction != "" {
				t.Fatalf("ongoing convergence recommended intervention: %s", failed.RecommendedAction)
			}
			saved, err := store.Resolve(t.Context(), "target-id")
			if err != nil {
				t.Fatal(err)
			}
			if saved.BootIntent == nil || saved.BootIntent.PowerOperationID != operation.ID {
				t.Fatal("request timeout erased accepted boot")
			}

		})
	}
}

func TestPowerRecoveryDoesNotRearmCanceledReservation(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error { m.BootIntent = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker.runWorker(ctx, resolved, operation, false)
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil || machine.BootIntent != nil {
		t.Fatalf("rearmed canceled restart: %#v, %v", machine.BootIntent, err)
	}
}

func TestExpiredSupersessionPreservesOnlyBootIntent(t *testing.T) {
	for _, action := range []domain.PowerAction{domain.PowerActionForceRestart, domain.PowerActionForceOff} {
		t.Run(string(action), func(t *testing.T) {
			broker, store, resolved := reviewPowerBroker(t)
			broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
			if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
				t.Fatal(err)
			}
			broker.NewID = func() (string, error) { return "replacement-op", nil }
			broker.Now = func() time.Time { return time.Now().Add(-24 * time.Hour) }
			operation, _, _, err := broker.submitOperation(t.Context(), resolved, action)
			if err != nil {
				t.Fatal(err)
			}
			broker.Now = nil
			broker.runWorker(t.Context(), resolved, operation, false)
			machine, err := store.Resolve(t.Context(), "target-id")
			if err != nil || (machine.BootIntent != nil) != (action == domain.PowerActionForceRestart) {
				t.Fatalf("terminal supersession has incorrect intent: %#v, %v", machine.BootIntent, err)
			}
		})
	}
}

func TestForceSupersessionUpgradesRestartDuringReplacementBoot(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error {
		m.State = domain.MachineStopped
		m.Runtime.Generation = "replacement-runtime"
		m.Runtime.Phase = domain.RuntimeLaunching
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	broker.NewID = func() (string, error) { return "replacement-op", nil }
	operation, _, _, err := broker.submitOperation(t.Context(), resolved, domain.PowerActionForceRestart)
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.resumeOperationRestart(t.Context(), resolved, operation); err != nil {
		t.Fatal(err)
	}
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || !machine.BootIntent.Force || machine.BootIntent.PowerOperationID != operation.ID {
		t.Fatalf("replacement restart policy was not upgraded: %#v", machine.BootIntent)
	}
	if machine.Runtime.Generation != "replacement-runtime" {
		t.Fatalf("supersession replaced an already booting runtime: %#v", machine.Runtime)
	}
}

func TestPowerRecoveryDoesNotRearmCanceledInheritedReservation(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	broker.NewID = func() (string, error) { return "replacement-op", nil }
	operation, _, _, err := broker.submitOperation(t.Context(), resolved, domain.PowerActionForceRestart)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error { m.BootIntent = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	broker.runWorker(ctx, resolved, operation, false)
	machine, err := store.Resolve(t.Context(), "target-id")
	if err != nil || machine.BootIntent != nil {
		t.Fatalf("rearmed canceled inherited restart: %#v, %v", machine.BootIntent, err)
	}
}
