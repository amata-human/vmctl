// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package vmd

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type powerTimeoutRuntime struct {
	startEntered     chan struct{}
	releaseStart     chan struct{}
	startMachine     domain.Machine
	launchPresent    atomic.Bool
	alive            atomic.Bool
	targetID         string
	runtime          domain.Runtime
	replacementKills atomic.Int32
}

func newPowerTimeoutRuntime() *powerTimeoutRuntime {
	return &powerTimeoutRuntime{
		startEntered: make(chan struct{}),
		releaseStart: make(chan struct{}),
		targetID:     "target-id",
		runtime: domain.Runtime{
			Generation: "replacement-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/replacement/qemu.pid", QMPPath: "/runtime/replacement/qmp.sock",
			PID: 4242, ProcessStartTime: 73, HostBootID: "host-boot", BootID: "replacement-boot",
		},
	}
}

func (r *powerTimeoutRuntime) PrepareStart(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	runtime := r.runtime
	runtime.Phase = domain.RuntimePrepared
	runtime.PID = 0
	runtime.ProcessStartTime = 0
	runtime.HostBootID = ""
	return &runtime, nil
}

func (r *powerTimeoutRuntime) Start(ctx context.Context, machine domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions) (*domain.Runtime, error) {
	r.startMachine = machine
	r.launchPresent.Store(true)
	close(r.startEntered)
	select {
	case <-r.releaseStart:
		r.launchPresent.Store(false)
		r.alive.Store(true)
		runtime := r.runtime
		return &runtime, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestPowerBrokerRestartRecoveryRetainsAcknowledgedNetworkBoot(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	bmc := domain.Machine{
		ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "bmc-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/bmc/qemu.pid", QMPPath: "/runtime/bmc/qmp.sock",
			PID: 4040, ProcessStartTime: 70, HostBootID: "host-boot",
		},
	}
	target := domain.Machine{
		ID: "target-id", Name: "target", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "original-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/original/qemu.pid", QMPPath: "/runtime/original/qmp.sock",
			PID: 4141, ProcessStartTime: 72, HostBootID: "host-boot",
		},
	}
	if err := store.Add(t.Context(), bmc); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}

	config := vmdconfig.Default()
	runtime := newPowerTimeoutRuntime()
	executor := lifecyclePowerExecutor{
		store: store, service: lifecycle.NewMachineService(store, nil, runtime, nil, config),
	}
	var reconciliationRequests atomic.Int32
	reconcileRequested := make(chan struct{}, 1)
	broker := &PowerBroker{
		Registry: fixedStateRegistry{directories: []string{directory}, configuration: config},
		Executor: executor,
		RequestReconcile: func(string, vmdconfig.VMDConfig, string) {
			reconciliationRequests.Add(1)
			select {
			case reconcileRequested <- struct{}{}:
			default:
			}
		},
	}
	t.Cleanup(broker.StopWorkers)

	bootDevice, err := broker.SetBootDevice(t.Context(), bmc.VsockCID, "network")
	if err != nil || bootDevice != "network" {
		t.Fatalf("SetBootDevice(network) = %q, %v", bootDevice, err)
	}
	stateValue, err := broker.Apply(t.Context(), bmc.VsockCID, "ForceRestart")
	if err != nil || stateValue != "on" {
		t.Fatalf("Apply(ForceRestart) = %q, %v", stateValue, err)
	}
	select {
	case <-reconcileRequested:
	case <-time.After(5 * time.Second):
		t.Fatal("restart reconciliation was not dispatched")
	}
	if got := reconciliationRequests.Load(); got != 1 {
		t.Fatalf("reconciliation requests = %d, want 1", got)
	}
	committed, err := store.Resolve(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if committed.BootIntent == nil {
		t.Fatalf("machine after restart acknowledgement = %#v, want durable restart", committed)
	}

	// The restart acknowledgement lets a Redfish implementation restore its
	// persistent disk selection before daemon recovery launches the replacement.
	bootDevice, err = broker.SetBootDevice(t.Context(), bmc.VsockCID, "disk")
	if err != nil || bootDevice != "disk" {
		t.Fatalf("SetBootDevice(disk) = %q, %v", bootDevice, err)
	}
	pending, err := store.Resolve(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.BootIntent == nil || testPendingNetwork(pending) {
		t.Fatalf("machine before restart recovery = %#v, want durable restart with next boot restored to disk", pending)
	}

	restartDone := make(chan error, 1)
	go func() {
		_, restartErr := executor.service.ReconcileRestart(t.Context(), target.ID)
		restartDone <- restartErr
	}()
	select {
	case <-runtime.startEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("restart recovery did not begin launching replacement QEMU")
	}
	launchedWithNetwork := runtime.startMachine.BootIntent != nil && runtime.startMachine.BootIntent.Option.Source == domain.BootNetwork
	runtime.completeLaunch()
	select {
	case restartErr := <-restartDone:
		if restartErr != nil {
			t.Fatalf("ReconcileRestart(): %v", restartErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart recovery did not finish replacement QEMU launch")
	}
	if !launchedWithNetwork {
		t.Fatal("replacement QEMU launched from restored disk state; want the network boot accepted with the restart")
	}
	restarted, err := store.Resolve(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.BootIntent != nil || testPendingNetwork(restarted) {
		t.Fatalf("machine after restart recovery = %#v, want consumed restart reservation and persistent disk order", restarted)
	}
}

func (*powerTimeoutRuntime) Stop(context.Context, domain.Machine) error { return nil }

func (r *powerTimeoutRuntime) Kill(_ context.Context, machine domain.Machine) error {
	if machine.Runtime != nil && machine.Runtime.Generation == r.runtime.Generation {
		r.replacementKills.Add(1)
		r.launchPresent.Store(false)
		r.alive.Store(false)
	}
	return nil
}

func (*powerTimeoutRuntime) Freeze(context.Context, domain.Machine) error { return nil }

func (*powerTimeoutRuntime) Unfreeze(context.Context, domain.Machine) error { return nil }

func (r *powerTimeoutRuntime) Alive(_ context.Context, machine domain.Machine) (bool, error) {
	if machine.ID != r.targetID {
		return true, nil
	}
	return r.alive.Load(), nil
}

func (r *powerTimeoutRuntime) RuntimeIdentity(_ context.Context, machine domain.Machine) (domain.ProcessIdentity, bool, error) {
	if machine.ID != r.targetID && machine.Runtime != nil {
		return domain.ProcessIdentity{
			PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID,
		}, true, nil
	}
	if !r.alive.Load() {
		return domain.ProcessIdentity{}, false, nil
	}
	return domain.ProcessIdentity{PID: r.runtime.PID, StartTime: r.runtime.ProcessStartTime, HostBootID: r.runtime.HostBootID}, true, nil
}

func (r *powerTimeoutRuntime) RuntimeLaunchPresent(context.Context, domain.Machine) (bool, error) {
	return r.launchPresent.Load(), nil
}

func (r *powerTimeoutRuntime) DiscoverRuntimes(_ context.Context, machine domain.Machine) ([]backend.RuntimeDiscovery, error) {
	if machine.ID != r.targetID || !r.alive.Load() {
		return nil, nil
	}
	return []backend.RuntimeDiscovery{{Runtime: r.runtime, Alive: true}}, nil
}

func (r *powerTimeoutRuntime) completeLaunch() {
	close(r.releaseStart)
}

type lifecyclePowerExecutor struct {
	storedPowerLifecycle
	store   *state.Store
	service lifecycle.MachineService
}

func (e lifecyclePowerExecutor) Inspect(ctx context.Context, _, target string, _ vmdconfig.VMDConfig) (domain.Machine, error) {
	return e.store.Resolve(ctx, target)
}

func (e lifecyclePowerExecutor) Apply(ctx context.Context, _, target, action string, _ vmdconfig.VMDConfig) error {
	force := action == "ForceRestart"
	_, err := e.service.Restart(ctx, target, force)
	return err
}

func TestPowerBrokerAcknowledgesCommittedRestartBeforeBackgroundReconciliationCompletes(t *testing.T) {
	for _, action := range []string{"GracefulRestart", "ForceRestart", "PowerCycle", "ACPowerCycle"} {
		t.Run(action, func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			bmc := domain.Machine{
				ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning,
				Runtime: &domain.Runtime{
					Generation: "bmc-generation", Phase: domain.RuntimeRunning,
					PIDFile: "/runtime/bmc/qemu.pid", QMPPath: "/runtime/bmc/qmp.sock",
					PID: 4040, ProcessStartTime: 70, HostBootID: "host-boot",
				},
			}
			target := domain.Machine{
				ID: "target-id", Name: "target", State: domain.MachineRunning,
				Runtime: &domain.Runtime{
					Generation: "original-generation", Phase: domain.RuntimeRunning,
					PIDFile: "/runtime/original/qemu.pid", QMPPath: "/runtime/original/qmp.sock",
					PID: 4141, ProcessStartTime: 72, HostBootID: "host-boot",
				},
			}
			if err := store.Add(t.Context(), bmc); err != nil {
				t.Fatal(err)
			}
			if err := store.Add(t.Context(), target); err != nil {
				t.Fatal(err)
			}
			if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
			runtime := newPowerTimeoutRuntime()
			config := vmdconfig.Default()
			config.PowerRequestTimeout = 5 * time.Second
			executor := lifecyclePowerExecutor{
				store: store, service: lifecycle.NewMachineService(store, nil, runtime, nil, config),
			}
			background := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
				return reconcile.StartupRuntime{ReconcileMachine: executor.service.Recover}, nil
			})
			backgroundCtx, cancelBackground := context.WithCancel(t.Context())
			backgroundDone := make(chan error, 1)
			go func() { backgroundDone <- background.Run(backgroundCtx) }()
			t.Cleanup(func() {
				cancelBackground()
				if err := <-backgroundDone; err != nil {
					t.Error(err)
				}
			})
			broker := &PowerBroker{
				Registry: fixedStateRegistry{directories: []string{directory}, configuration: config},
				Executor: executor, RequestReconcile: background.RequestMachine,
			}
			t.Cleanup(broker.StopWorkers)

			applyDone := make(chan error, 1)
			go func() {
				stateValue, err := broker.Apply(t.Context(), bmc.VsockCID, action)
				if err == nil && stateValue != "on" {
					err = &unexpectedPowerStateError{received: stateValue}
				}
				applyDone <- err
			}()
			select {
			case <-runtime.startEntered:
			case <-time.After(5 * time.Second):
				t.Fatalf("background reconciliation did not begin BMC %s", action)
			}
			select {
			case err := <-applyDone:
				if err != nil {
					t.Fatalf("Apply(%s): %v", action, err)
				}
			case <-time.After(time.Second):
				t.Fatalf("Apply(%s) waited for replacement QEMU launch", action)
			}
			pending, err := store.Resolve(t.Context(), target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if pending.State != domain.MachineStopped || pending.Runtime == nil || pending.BootIntent == nil ||
				pending.Runtime.Generation != runtime.runtime.Generation || pending.Runtime.Phase != domain.RuntimeLaunching {
				t.Errorf("machine after acknowledged BMC %s = %#v, want stopped with launching replacement runtime", action, pending)
			}
			operation, err := store.LatestPowerOperation(t.Context(), target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !operation.Status.Active() || pending.LastReconciledAt != nil {
				t.Fatalf("launch still in progress: operation=%s reconciled=%v", operation.Status, pending.LastReconciledAt)
			}
			wantForce := action != "GracefulRestart"
			if pending.BootIntent != nil && pending.BootIntent.Force != wantForce {
				t.Errorf("machine after acknowledged BMC %s force = %t, want %t", action, pending.BootIntent.Force, wantForce)
			}

			runtime.completeLaunch()
			var recovered domain.Machine
			deadline := time.Now().Add(5 * time.Second)
			for {
				recovered, err = store.Resolve(t.Context(), target.ID)
				if err != nil {
					t.Fatal(err)
				}
				if recovered.State == domain.MachineRunning && recovered.Runtime != nil && recovered.BootIntent == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("machine after BMC background reconciliation = %#v, QEMU alive = %t", recovered, runtime.alive.Load())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if recovered.Runtime.Generation != runtime.runtime.Generation || !runtime.alive.Load() {
				t.Fatalf("machine after BMC background reconciliation = %#v, QEMU alive = %t", recovered, runtime.alive.Load())
			}
			operation, err = store.PowerOperation(t.Context(), operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			if operation.Status != domain.PowerOperationSucceeded || recovered.LastReconciledAt == nil {
				t.Fatalf("completed boot: operation=%s reconciled=%v", operation.Status, recovered.LastReconciledAt)
			}
			if kills := runtime.replacementKills.Load(); kills != 0 {
				t.Fatalf("reconciliation killed the BMC replacement runtime %d times", kills)
			}
		})
	}
}

type unexpectedPowerStateError struct{ received string }

func (e *unexpectedPowerStateError) Error() string {
	return "unexpected power state: " + e.received
}
