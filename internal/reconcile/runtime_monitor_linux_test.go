// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

const runtimeExitMonitorHelper = "VM_RUNTIME_EXIT_MONITOR_HELPER"

func TestRuntimeEpollFDRejectsDescriptorOutsideEventRange(t *testing.T) {
	if _, err := runtimeEpollFD(-1); err == nil {
		t.Fatal("runtimeEpollFD(-1) error = nil")
	}
	if strconv.IntSize == 32 {
		return
	}
	fd := int(int64(math.MaxInt32) + 1)
	if _, err := runtimeEpollFD(fd); err == nil {
		t.Fatalf("runtimeEpollFD(%d) error = nil", fd)
	}
}

func TestRuntimeExitMonitorHelper(t *testing.T) {
	if os.Getenv(runtimeExitMonitorHelper) == "" {
		return
	}
	for {
		time.Sleep(time.Hour)
	}
}

func TestRuntimeExitMonitorRequestsReconciliationOnProcessSignal(t *testing.T) {
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		t.Run(signal.String(), func(t *testing.T) {
			command := startRuntimeExitMonitorHelper(t)
			identity, err := runtimeprocess.Live().Identity(command.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			directory := t.TempDir()
			store := state.MustNew(directory)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			machineID := "signal-machine-" + signal.String()
			if err := store.Add(t.Context(), domain.Machine{
				ID: machineID, Name: machineID, State: domain.MachineRunning,
				Runtime: &domain.Runtime{
					Generation: "runtime-generation", Phase: domain.RuntimeRunning,
					PID: identity.PID, ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID,
				},
			}); err != nil {
				t.Fatal(err)
			}
			registered := make(chan runtimeWatch, 1)
			reconciled := make(chan backgroundRequest, 1)
			monitor := NewRuntimeExitMonitor(testStoreOpener(store), func(directory string, config vmdconfig.VMDConfig) {
				reconciled <- backgroundRequest{directory: directory, config: config}
			}, nil)
			monitor.SweepInterval = time.Hour
			monitor.PollInterval = 5 * time.Millisecond
			monitor.watchRegistered = func(watch runtimeWatch) { registered <- watch }
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- monitor.Run(ctx) }()
			config := vmdconfig.Default()
			monitor.Request(directory, config)
			select {
			case watch := <-registered:
				if watch.key.machineID != machineID || watch.identity.PID != identity.PID ||
					watch.identity.StartTime != identity.StartTime || watch.identity.HostBootID != identity.HostBootID {
					t.Fatalf("registered watch = %#v", watch)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("runtime pidfd was not registered")
			}

			started := time.Now()
			if err := command.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			select {
			case request := <-reconciled:
				if request.directory != directory || request.config != config {
					t.Fatalf("reconciliation request = %#v", request)
				}
				if elapsed := time.Since(started); elapsed > 2*time.Second {
					t.Fatalf("process exit notification took %s", elapsed)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("process exit did not request reconciliation")
			}
			assertSignaledProcessExit(t, command, signal)
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("runtime exit monitor did not stop")
			}
		})
	}
}

func TestRuntimeExitMonitorRejectsReusedPIDIdentity(t *testing.T) {
	command := startRuntimeExitMonitorHelper(t)
	identity, err := runtimeprocess.Live().Identity(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	store := state.MustNew(directory)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{
		ID: "reused-pid-machine", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "stale-runtime", Phase: domain.RuntimeRunning,
			PID: identity.PID, ProcessStartTime: identity.StartTime + 1, HostBootID: identity.HostBootID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	reconciled := make(chan struct{}, 1)
	registered := make(chan struct{}, 1)
	monitor := NewRuntimeExitMonitor(testStoreOpener(store), func(string, vmdconfig.VMDConfig) { reconciled <- struct{}{} }, nil)
	monitor.SweepInterval = time.Hour
	monitor.PollInterval = 5 * time.Millisecond
	monitor.watchRegistered = func(runtimeWatch) { registered <- struct{}{} }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- monitor.Run(ctx) }()
	monitor.Request(directory, vmdconfig.Default())
	select {
	case <-reconciled:
	case <-time.After(5 * time.Second):
		t.Fatal("identity mismatch did not request reconciliation")
	}
	select {
	case <-registered:
		t.Fatal("pidfd registered for a reused process identity")
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	stopRuntimeExitMonitorHelper(t, command)
}

func TestRuntimeExitMonitorPeriodicSweepRequestsReconciliation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	// Schema migrations are setup, not part of the sweep's response deadline.
	if _, err := store.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	reconciled := make(chan struct{}, 1)
	monitor := NewRuntimeExitMonitor(testStoreOpener(store), func(string, vmdconfig.VMDConfig) {
		// Repeated sweeps coalesce, just as requests to the background service do.
		select {
		case reconciled <- struct{}{}:
		default:
		}
	}, nil)
	monitor.SweepInterval = 20 * time.Millisecond
	monitor.PollInterval = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- monitor.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	monitor.Request(store.Dir(), vmdconfig.Default())
	select {
	case <-reconciled:
	case <-time.After(5 * time.Second):
		t.Fatal("periodic sweep did not request reconciliation")
	}
}

func TestRuntimeExitMonitorReconcilesKilledRuntimeWithoutForegroundRequest(t *testing.T) {
	command := startRuntimeExitMonitorHelper(t)
	identity, err := runtimeprocess.Live().Identity(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	store := state.MustNew(directory)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	const machineID = "externally-killed-machine"
	if err := store.Add(t.Context(), domain.Machine{
		ID: machineID, Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "runtime-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/qemu.pid", PID: identity.PID,
			ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID,
			NICs: []domain.RuntimeNIC{{Tap: "vmt-signal", NamespacePID: 42}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	network := &runtimeExitRecoveryNetwork{released: make(chan domain.NetworkAttachment, 1)}
	inspector := runtimeprocess.Live()
	background := NewBackgroundService(func(string, vmdconfig.VMDConfig) (StartupRuntime, error) {
		machines := lifecycle.NewMachineService(store, nil, exitRecoveryRuntime{inspect: inspector}, network)
		return StartupRuntime{Reconcile: machines.RecoverAll, ReconcileMachine: machines.Recover}, nil
	})
	registered := make(chan struct{}, 1)
	monitor := NewRuntimeExitMonitor(testStoreOpener(store), background.Request, nil)
	monitor.RequestMachineReconcile = background.RequestMachine
	monitor.SweepInterval = time.Hour
	monitor.PollInterval = 5 * time.Millisecond
	monitor.watchRegistered = func(runtimeWatch) { registered <- struct{}{} }
	ctx, cancel := context.WithCancel(t.Context())
	backgroundDone := make(chan error, 1)
	monitorDone := make(chan error, 1)
	go func() { backgroundDone <- background.Run(ctx) }()
	go func() { monitorDone <- monitor.Run(ctx) }()
	monitor.Request(directory, vmdconfig.Default())
	select {
	case <-registered:
	case <-time.After(5 * time.Second):
		t.Fatal("runtime pidfd was not registered")
	}
	if err := command.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	assertSignaledProcessExit(t, command, syscall.SIGKILL)
	select {
	case attachment := <-network.released:
		if len(attachment.NICs) != 1 || attachment.NICs[0].Tap != "vmt-signal" {
			t.Fatalf("released network attachment = %#v", attachment)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("killed runtime networking was not released")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		machine, resolveErr := store.MachineByID(t.Context(), machineID)
		if resolveErr != nil {
			t.Fatal(resolveErr)
		}
		if machine.State == domain.MachineStopped && machine.Runtime == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("machine after QEMU exit = %#v, want stopped without runtime", machine)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	for _, done := range []<-chan error{monitorDone, backgroundDone} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

type runtimeExitRecoveryNetwork struct {
	released chan domain.NetworkAttachment
}

func (*runtimeExitRecoveryNetwork) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	return domain.NetworkAttachment{}, nil
}

func (n *runtimeExitRecoveryNetwork) Release(_ context.Context, attachment domain.NetworkAttachment) error {
	n.released <- attachment
	return nil
}

func (*runtimeExitRecoveryNetwork) Destroy(context.Context, domain.Network) error { return nil }

func testStoreOpener(store *state.Store) state.StoreOpener {
	return func(string, vmdconfig.VMDConfig) (*state.Store, func() error, error) {
		return store, func() error { return nil }, nil
	}
}

func startRuntimeExitMonitorHelper(t *testing.T) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestRuntimeExitMonitorHelper$") // #nosec G204 -- this launches the current test binary as a disposable runtime
	command.Env = append(os.Environ(), runtimeExitMonitorHelper+"=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState != nil {
			return
		}
		stopRuntimeExitMonitorHelper(t, command)
	})
	return command
}

func stopRuntimeExitMonitorHelper(t *testing.T, command *exec.Cmd) {
	t.Helper()
	if command.ProcessState != nil {
		return
	}
	killErr := command.Process.Kill()
	waitErr := command.Wait()
	var exitErr *exec.ExitError
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		t.Errorf("kill runtime helper: %v", killErr)
	}
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		t.Errorf("wait for runtime helper: %v", waitErr)
	}
}

func assertSignaledProcessExit(t *testing.T, command *exec.Cmd, signal syscall.Signal) {
	t.Helper()
	err := command.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("runtime helper Wait() error = %v", err)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != signal {
		t.Fatalf("runtime helper status = %#v, want signal %s", exitErr.Sys(), signal)
	}
}

// The monitor only schedules; the machine service owns runtime cleanup.
type exitRecoveryRuntime struct {
	backend.VM
	inspect runtimeprocess.Inspector
}

func (r exitRecoveryRuntime) Alive(_ context.Context, machine domain.Machine) (bool, error) {
	matched, _, err := r.inspect.Match(runtimeprocess.Identity{PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID})
	return matched, err
}
