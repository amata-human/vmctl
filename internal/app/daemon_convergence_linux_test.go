// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestDaemonConvergenceProcessHelper(t *testing.T) {
	if os.Getenv("VM_DAEMON_CONVERGENCE_HELPER") != "1" {
		return
	}
	for {
		time.Sleep(time.Hour)
	}
}

func TestDaemonListConvergesAfterProcessWatchRegistrationFailure(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestDaemonConvergenceProcessHelper$") // #nosec G204 -- current test binary, no hypervisor or host VM
	command.Env = append(os.Environ(), "VM_DAEMON_CONVERGENCE_HELPER=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState != nil {
			return
		}
		if err := command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		var exitErr *exec.ExitError
		if err := command.Wait(); err != nil && !errors.As(err, &exitErr) {
			t.Error(err)
		}
	})
	identity, err := runtimeprocess.Live().Identity(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{
		ID: "missed-exit", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "test-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/test.pid", PID: identity.PID,
			ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	machines := lifecycle.NewMachineService(store, nil, daemonConvergenceRuntime{}, nil)
	background := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
		return reconcile.StartupRuntime{Reconcile: machines.RecoverAll, ReconcileMachine: machines.Recover}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Hold periodic recovery until after the stale read, avoiding timing assumptions.
	allowRecovery := make(chan struct{})
	registrationFailed := make(chan struct{})
	// The daemon shares one Store across foreground and recovery runtimes.
	openStore := func(string, vmdconfig.VMDConfig) (*state.Store, func() error, error) {
		return store, func() error { return nil }, nil
	}
	monitor := reconcile.NewRuntimeExitMonitor(openStore, func(directory string, config vmdconfig.VMDConfig) {
		// A delayed goroutine may reach its first sweep before the initial scan.
		// Let that scan attempt registration before gating later periodic work.
		select {
		case <-registrationFailed:
		default:
			return
		}
		select {
		case <-allowRecovery:
			background.Request(directory, config)
		case <-ctx.Done():
		}
	}, nil)
	monitor.RequestMachineReconcile = background.RequestMachine
	var once sync.Once
	monitor.OpenPIDFD = func(int, int) (int, error) {
		once.Do(func() { close(registrationFailed) })
		return -1, syscall.EMFILE
	}
	monitor.PollInterval = time.Millisecond
	config := vmdconfig.Default()
	config.ReconciliationInterval = 20 * time.Millisecond
	monitor.Request(store.Dir(), config)
	monitorDone, backgroundDone := make(chan error, 1), make(chan error, 1)
	go func() { monitorDone <- monitor.Run(ctx) }()
	go func() { backgroundDone <- background.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		for _, done := range []<-chan error{monitorDone, backgroundDone} {
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("recovery worker did not stop")
			}
		}
	})
	select {
	case <-registrationFailed:
	case <-time.After(5 * time.Second):
		t.Fatal("process watch registration was not attempted")
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var exitErr *exec.ExitError
	if err := command.Wait(); !errors.As(err, &exitErr) {
		t.Fatalf("killed helper exit = %v", err)
	}
	factory := NewRuntimeFactory(RuntimeDependencies{OpenStore: openStore, MachineRecovery: func(*state.Store) func(context.Context, string) error {
		return func(context.Context, string) error {
			return errors.New("daemon list must not invoke foreground recovery")
		}
	}})
	runtime, err := factory(t.Context(), Scope{StateDir: store.Dir(), DaemonRequest: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	before, err := runtime.Machines.List(t.Context(), ListMachinesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Machines) != 1 || before.Machines[0].State != domain.MachineRunning {
		t.Fatalf("list before fallback = %+v, want saved running state", before)
	}
	close(allowRecovery)
	deadline := time.Now().Add(5 * time.Second)
	for {
		after, err := runtime.Machines.List(t.Context(), ListMachinesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if len(after.Machines) == 1 && after.Machines[0].State == domain.MachineStopped && after.Machines[0].Runtime == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon list did not converge after missed exit: %+v", after)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type daemonConvergenceRuntime struct{ backend.VM }

func (daemonConvergenceRuntime) Alive(_ context.Context, machine domain.Machine) (bool, error) {
	matched, _, err := runtimeprocess.Live().Match(runtimeprocess.Identity{
		PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID,
	})
	return matched, err
}
