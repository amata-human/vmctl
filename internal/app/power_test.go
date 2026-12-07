// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestPowerExecutorUsesTypedMachineOperations(t *testing.T) {
	config := vmdconfig.Default()
	config.DatabaseLockTimeout = 47 * time.Second
	directory := t.TempDir()
	machine := domain.Machine{
		ID: "target-id", Name: "target", State: domain.MachineRunning,
		// Restart is deliberately absent from CLI JSON. Typed inspection must
		// preserve it along with the public snapshot fields.
		BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, Force: true},
	}
	var calls []string
	closed := 0
	change := func(operation string) ChangeMachineState {
		return func(_ context.Context, request MachineTargetRequest) (MachineResponse, error) {
			if request.Target != machine.ID {
				t.Fatalf("%s target = %q", operation, request.Target)
			}
			calls = append(calls, operation)
			return MachineResponse{Machine: machine}, nil
		}
	}
	executor := powerExecutor{factory: func(_ context.Context, scope Scope) (Runtime, error) {
		if scope.StateDir != directory || scope.WorkingDir != directory || scope.VMDConfig != config || !scope.DaemonRequest || scope.ProcessOnly {
			t.Fatal("power operation received the wrong application scope")
		}
		return Runtime{
			StateDir: directory,
			Machines: MachineService{
				Inspect: InspectMachine(change("inspect")), Stop: change("stop"), Kill: change("kill"),
				Start: func(_ context.Context, request StartMachineRequest) (MachineResponse, error) {
					if request != (StartMachineRequest{Target: machine.ID}) {
						t.Fatalf("start request = %#v", request)
					}
					calls = append(calls, "start")
					return MachineResponse{Machine: machine}, nil
				},
			},
			Close: func() error { closed++; return nil },
		}, nil
	}}
	observed, err := executor.Inspect(t.Context(), directory, machine.ID, config)
	if err != nil || !reflect.DeepEqual(observed, machine) {
		t.Fatalf("Inspect = %#v, %v; want the complete typed machine", observed, err)
	}
	for _, action := range []string{"On", "ForceOn", "GracefulShutdown", "ForceOff"} {
		if err := executor.Apply(t.Context(), directory, machine.ID, action, config); err != nil {
			t.Fatalf("Apply(%s): %v", action, err)
		}
	}
	if !reflect.DeepEqual(calls, []string{"inspect", "start", "start", "stop", "kill"}) || closed != 5 {
		t.Fatalf("calls = %#v, closed runtimes = %d", calls, closed)
	}
}

func TestPowerExecutorUsesExactTargetWithoutMaintenance(t *testing.T) {
	config := vmdconfig.Default()
	var exact []string
	fullReconcile := false
	machine := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineRunning}
	service := NewMachineService(MachineServiceConfig{
		VMDConfig: config,
		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			if target != machine.ID {
				t.Fatalf("resolved target = %q", target)
			}
			return machine, nil
		},

		StartResolved: func(_ context.Context, target string, _ ...backend.StartOptions) (domain.Machine, error) {
			return machine, nil
		},
		StopResolved: func(context.Context, string) (domain.Machine, error) { return machine, nil },
		KillResolved: func(context.Context, string) (domain.Machine, error) { return machine, nil },
	})
	executor := powerExecutor{factory: func(context.Context, Scope) (Runtime, error) {
		return Runtime{Machines: service}, nil
	}}
	if _, err := executor.Inspect(t.Context(), "/state", machine.ID, config); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"On", "GracefulShutdown", "ForceOff"} {
		if err := executor.Apply(t.Context(), "/state", machine.ID, action, config); err != nil {
			t.Fatalf("Apply(%s): %v", action, err)
		}
	}
	if fullReconcile {
		t.Fatal("BMC power operation invoked full-directory reconciliation")
	}
	if len(exact) != 0 {
		t.Fatalf("exact reconciliation targets = %#v", exact)
	}
}

type powerTestRegistry struct {
	directory string
}

func (r powerTestRegistry) Register(context.Context, string, vmdconfig.VMDConfig) error {
	return nil
}

func (r powerTestRegistry) Directories() ([]string, error) {
	return []string{r.directory}, nil
}

func TestPowerBrokerForceRestartDoesNotReconcileUnrelatedMachines(t *testing.T) {
	config := vmdconfig.Default()
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{
		ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning,
	}
	target := domain.Machine{
		ID: "target-id", Name: "target", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "target-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/target/qemu.pid", QMPPath: "/runtime/target/qmp.sock",
			PID: 4141, ProcessStartTime: 72, HostBootID: "host-boot", Accelerator: acceleration.TCG,
		},
	}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var exact []string
	fullReconcile := false
	machines := map[string]domain.Machine{bmc.ID: bmc, target.ID: target}
	service := NewMachineService(MachineServiceConfig{
		VMDConfig: config,
		ResolveMachine: func(_ context.Context, machineID string) (domain.Machine, error) {
			return machines[machineID], nil
		},
	})
	executor := powerExecutor{factory: func(_ context.Context, scope Scope) (Runtime, error) {
		current, err := state.New(scope.StateDir, scope.VMDConfig)
		if err != nil {
			return Runtime{}, err
		}
		return Runtime{Machines: service, machinePower: lifecycle.NewMachineService(current, nil, nil, nil, scope.VMDConfig), Close: current.Close}, nil
	}}
	var requested []string
	reconcileRequested := make(chan struct{}, 1)
	broker := vmd.PowerBroker{
		Registry: powerTestRegistry{directory: directory}, Executor: executor,
		RequestReconcile: func(_ string, _ vmdconfig.VMDConfig, machineID string) {
			requested = append(requested, machineID)
			reconcileRequested <- struct{}{}
		},
	}
	t.Cleanup(broker.StopWorkers)
	powerState, err := broker.Apply(t.Context(), bmc.VsockCID, "ForceRestart")
	if err != nil || powerState != "on" {
		t.Fatalf("Apply(ForceRestart) = %q, %v", powerState, err)
	}
	if fullReconcile {
		t.Fatal("Redfish ForceRestart invoked full-directory reconciliation")
	}
	if len(exact) != 0 {
		t.Fatalf("exact reconciliation targets = %#v, want none before restart acceptance", exact)
	}
	select {
	case <-reconcileRequested:
	case <-time.After(time.Second):
		t.Fatal("background restart reconciliation was not requested")
	}
	if !reflect.DeepEqual(requested, []string{target.ID}) {
		t.Fatalf("background reconciliation requests = %#v, want target only", requested)
	}
}

func TestPowerExecutorPreservesApplicationError(t *testing.T) {
	cause := errors.New("application runtime could not be opened")
	executor := powerExecutor{factory: func(context.Context, Scope) (Runtime, error) { return Runtime{}, cause }}
	_, err := executor.Inspect(t.Context(), t.TempDir(), "target-id", vmdconfig.Default())
	if !errors.Is(err, cause) {
		t.Fatalf("Inspect error = %v, want original application error", err)
	}
	if err.Error() != "BMC power operation could not be completed" {
		t.Fatalf("Inspect diagnostic = %q", err)
	}
}

func TestPowerExecutorPreservesOperationAndCleanupFailures(t *testing.T) {
	for _, failOperation := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleanup", true: "operation and cleanup"}[failOperation], func(t *testing.T) {
			cause := &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "target is busy"}
			cleanup := errors.New("runtime release failed")
			var stderr bytes.Buffer
			closed := 0
			executor := powerExecutor{stderr: &stderr, factory: func(context.Context, Scope) (Runtime, error) {
				return Runtime{
					Machines: MachineService{Kill: func(context.Context, MachineTargetRequest) (MachineResponse, error) {
						if failOperation {
							return MachineResponse{}, cause
						}
						return MachineResponse{}, nil
					}},
					Close: func() error { closed++; return cleanup },
				}, nil
			}}
			err := executor.Apply(t.Context(), "/state", "target-id", "ForceOff", vmdconfig.Default())
			if !errors.Is(err, cleanup) || closed != 1 {
				t.Fatalf("Apply error = %v, closed runtimes = %d", err, closed)
			}
			if failOperation && (!errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeConflict)) {
				t.Fatalf("original classified failure was lost: %v", err)
			}
			if err.Error() != "BMC power operation could not be completed" || stderr.Len() != 0 {
				t.Fatalf("terminal error was exposed or rendered inside the service: %q; stderr bytes = %d", err, stderr.Len())
			}
		})
	}
}

func TestPowerExecutorPreservesRequestContext(t *testing.T) {
	t.Setenv("VM_POWER_TEST_VALUE", "scoped-value")
	directory := t.TempDir()
	config := vmdconfig.Default()
	closed, monitored := false, false
	cause := errors.New("operation failed")
	executor := powerExecutor{
		factory: func(ctx context.Context, scope Scope) (Runtime, error) {
			if got, ok := invocation.Directory(ctx); !ok || got != directory {
				t.Fatalf("request directory = %q, present = %t", got, ok)
			}
			if got, ok := invocation.LookupEnv(ctx, "VM_POWER_TEST_VALUE"); !ok || got != "scoped-value" {
				t.Fatal("request environment was not passed to the application")
			}
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > config.ActionTimeout {
				t.Fatal("BMC operation did not retain the action timeout")
			}
			return Runtime{
				Machines: MachineService{Inspect: func(context.Context, MachineTargetRequest) (MachineResponse, error) {
					return MachineResponse{}, cause
				}},
				Close: func() error { closed = true; return nil },
			}, nil
		},
		requestMonitor: func(got string, gotConfig vmdconfig.VMDConfig) {
			if !closed || got != directory || gotConfig != config {
				t.Fatal("runtime watches were refreshed before cleanup or with the wrong scope")
			}
			monitored = true
		},
	}
	_, err := executor.Inspect(t.Context(), directory, "target-id", config)
	if !errors.Is(err, cause) || !monitored {
		t.Fatalf("Inspect error = %v, monitor refreshed = %t", err, monitored)
	}
}

func TestPowerExecutorTimeoutClosesRuntime(t *testing.T) {
	config := vmdconfig.Default()
	closed := false
	executor := powerExecutor{factory: func(context.Context, Scope) (Runtime, error) {
		return Runtime{
			Machines: MachineService{Stop: func(ctx context.Context, _ MachineTargetRequest) (MachineResponse, error) {
				<-ctx.Done()
				return MachineResponse{}, ctx.Err()
			}},
			Close: func() error { closed = true; return nil },
		}, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := executor.Apply(ctx, "/state", "target-id", "GracefulShutdown", config)
	if !errors.Is(err, context.DeadlineExceeded) || !closed {
		t.Fatalf("Apply error = %v, runtime closed = %t", err, closed)
	}
}

func TestPowerExecutorRejectsUnsupportedAndUnavailableOperations(t *testing.T) {
	for _, action := range []string{"unknown"} {
		err := (powerExecutor{}).Apply(t.Context(), "/state", "target-id", action, vmdconfig.Default())
		if err == nil || err.Error() != "BMC power action is not supported" {
			t.Fatalf("Apply(%s) error = %v", action, err)
		}
	}
	_, err := (powerExecutor{}).Inspect(t.Context(), "/state", "target-id", vmdconfig.Default())
	if err == nil || err.Error() != "BMC power application runtime is unavailable" {
		t.Fatalf("Inspect error = %v", err)
	}
	for _, operation := range []string{"inspect", "On", "GracefulShutdown", "ForceOff", "ForceRestart", "PowerCycle"} {
		closed := false
		executor := powerExecutor{factory: func(context.Context, Scope) (Runtime, error) {
			return Runtime{Close: func() error { closed = true; return nil }}, nil
		}}
		if operation == "inspect" {
			_, err = executor.Inspect(t.Context(), "/state", "target-id", vmdconfig.Default())
		} else {
			err = executor.Apply(t.Context(), "/state", "target-id", operation, vmdconfig.Default())
		}
		if err == nil || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || !closed {
			t.Fatalf("%s error = %v, runtime closed = %t", operation, err, closed)
		}
	}
}

func TestPowerExecutorDrivesLifecycleThroughSharedApplicationRuntime(t *testing.T) {
	config := vmdconfig.Default()
	directory := t.TempDir()
	stores := state.NewSharedStores()
	store, release, err := stores.Open(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
		if err := stores.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: "machine-id", Name: "node", DiskPath: "/images/node.qcow2",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, State: domain.MachineStopped,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := qemudry.New(t.TempDir())
	executor := powerExecutor{factory: NewRuntimeFactory(RuntimeDependencies{
		OpenStore: stores.Open, Backend: qemubackend.NewWithClient(runtime),
	})}
	for _, step := range []struct {
		action string
		state  domain.MachineState
	}{
		{action: "On", state: domain.MachineRunning},
		{action: "GracefulShutdown", state: domain.MachineStopped},
		{action: "ForceOn", state: domain.MachineRunning},
		{action: "ForceOff", state: domain.MachineStopped},
	} {
		if err := executor.Apply(t.Context(), directory, machine.ID, step.action, config); err != nil {
			t.Fatalf("Apply(%s): %v", step.action, err)
		}
		saved, err := store.Resolve(t.Context(), machine.ID)
		if err != nil || saved.State != step.state {
			t.Fatalf("%s saved state = %s, %v; want %s", step.action, saved.State, err, step.state)
		}
		observed, err := executor.Inspect(t.Context(), directory, machine.ID, config)
		if err != nil || !reflect.DeepEqual(observed, saved) {
			t.Fatalf("%s inspection differs from saved state: %v", step.action, err)
		}
	}
}

func TestDevicePowerExecutorUsesSharedLifecycleAndRechecksAuthority(t *testing.T) {
	config := vmdconfig.Default()
	directory := t.TempDir()
	stores := state.NewSharedStores()
	store, release, err := stores.Open(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(release(), stores.Close()); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{ID: "chip-id", Name: "chip", DiskPath: "/images/chip.qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	backend := qemudry.New(t.TempDir())
	executor := powerExecutor{factory: NewRuntimeFactory(RuntimeDependencies{OpenStore: stores.Open, Backend: qemubackend.NewWithClient(backend)})}
	authorize := func(context.Context) error { return nil }
	if err := executor.EnsureDeviceOn(t.Context(), directory, machine.ID, authorize, config); err != nil {
		t.Fatal(err)
	}
	first, err := store.Resolve(t.Context(), machine.ID)
	if err != nil || first.State != domain.MachineRunning || first.Runtime == nil {
		t.Fatalf("off chip did not start: %+v %v", first, err)
	}
	if err := executor.EnsureDeviceOn(t.Context(), directory, machine.ID, authorize, config); err != nil {
		t.Fatal(err)
	}
	second, err := store.Resolve(t.Context(), machine.ID)
	if err != nil || second.Runtime.Generation != first.Runtime.Generation {
		t.Fatalf("running chip restarted: %v", err)
	}
	denied := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "chip authority revoked"}
	err = executor.EnsureDeviceOn(t.Context(), directory, machine.ID, func(context.Context) error { return denied }, config)
	if !errors.Is(err, denied) || diagnostic.Primary(err).Code != diagnostic.CodePermission {
		t.Fatalf("lost authorization error: %v", err)
	}
	want := "device power operation could not be completed\n  system error: chip authority revoked"
	if err.Error() != want {
		t.Fatalf("error=%q; want %q", err, want)
	}
}

type recordingMachinePower struct {
	lifecycle.PowerControl
	calls []string
	cause error
}

func (p *recordingMachinePower) ApplyShutdownOperation(context.Context, domain.PowerOperation) (domain.Machine, error) {
	return domain.Machine{}, errors.New("unexpected shutdown operation")
}

func (p *recordingMachinePower) RequestPowerRestart(_ context.Context, target string, force bool, generation, operationID string) (domain.Machine, error) {
	if target != "target" || !force || generation != "original" || operationID != "operation" {
		return domain.Machine{}, errors.New("restart request lost its runtime or operation identity")
	}
	p.calls = append(p.calls, "reserve")
	return domain.Machine{ID: target}, p.cause
}

func (p *recordingMachinePower) RecoverPowerRestart(_ context.Context, operation domain.PowerOperation) error {
	if operation.ID != "operation" || operation.TargetMachineID != "target" {
		return errors.New("recovery lost its operation identity")
	}
	p.calls = append(p.calls, "recover")
	return p.cause
}

func (p *recordingMachinePower) FailPowerOperation(_ context.Context, failure lifecycle.PowerFailure) error {
	if failure.Operation.ID != "operation" || failure.Code != "deadline" {
		return errors.New("finalization lost its operation or failure")
	}
	p.calls = append(p.calls, "fail")
	return p.cause
}

func TestPowerExecutorUsesScopedLifecycleForDurableIntent(t *testing.T) {
	cause := &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart intent was replaced by another operation"}
	control := &recordingMachinePower{cause: cause}
	closed := 0
	executor := powerExecutor{factory: func(_ context.Context, scope Scope) (Runtime, error) {
		if scope.StateDir != "/state" || !scope.DaemonRequest {
			t.Fatalf("incorrect lifecycle scope: %#v", scope)
		}
		return Runtime{machinePower: control, Close: func() error { closed++; return nil }}, nil
	}}
	config := vmdconfig.Default()
	operation := domain.PowerOperation{ID: "operation", TargetMachineID: "target"}
	_, reserveErr := executor.RequestRestart(t.Context(), "/state", "target", true, "original", "operation", config)
	recoverErr := executor.RecoverRestart(t.Context(), "/state", operation, config)
	failErr := executor.FailOperation(t.Context(), "/state", lifecycle.PowerFailure{Operation: operation, Code: "deadline"}, config)
	for _, err := range []error{reserveErr, recoverErr, failErr} {
		if !errors.Is(err, cause) || err.Error() != cause.Error() {
			t.Fatalf("lifecycle cause was lost: %v", err)
		}
	}
	if closed != 3 || !reflect.DeepEqual(control.calls, []string{"reserve", "recover", "fail"}) {
		t.Fatalf("calls = %v, runtimes closed = %d", control.calls, closed)
	}
}

func TestBMCForceAcknowledgesIntentWhileClaimIsHeld(t *testing.T) {
	for _, action := range []string{"ForceOff", "ForceRestart"} {
		t.Run(action, func(t *testing.T) {
			directory := t.TempDir()
			config := vmdconfig.Default()
			pool := state.NewSharedStores()
			store, releaseStore, err := pool.Open(directory, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := releaseStore(); err != nil {
					t.Error(err)
				}
			})
			bmc := domain.Machine{ID: "bmc", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
			target := domain.Machine{ID: "host", Name: "host", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, Accelerator: acceleration.TCG}}
			for _, m := range []domain.Machine{bmc, target} {
				if err := store.Add(t.Context(), m); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
			release, err := store.ClaimMachineOperation(t.Context(), target.ID)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := release(); err != nil {
					t.Error(err)
				}
			})
			wait, unwatch := store.WatchShutdown(t.Context(), target.ID)
			defer unwatch()
			jobs := make(chan string, 2)
			broker := vmd.PowerBroker{Registry: powerTestRegistry{directory: directory}, OpenStore: pool.Open, Executor: powerExecutor{factory: func(context.Context, Scope) (Runtime, error) {
				return Runtime{machinePower: lifecycle.NewMachineService(store, nil, nil, nil, config)}, nil
			}}, RequestReconcile: func(_ string, _ vmdconfig.VMDConfig, id string) { jobs <- id }}
			t.Cleanup(broker.StopWorkers)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if power, err := broker.Apply(ctx, bmc.VsockCID, action); err != nil || power != "on" {
				t.Fatalf("apply = %q, %v", power, err)
			}
			select {
			case id := <-jobs:
				if id != target.ID {
					t.Fatal(id)
				}
			default:
				t.Fatal("acknowledged without scheduling the target")
			}
			if !errors.Is(context.Cause(wait), invocation.ErrShutdownWaitInterrupted) {
				t.Fatal("acknowledged without waking exit observation")
			}
			saved, err := store.MachineByID(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			op, err := store.ActivePowerOperation(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if action == "ForceOff" {
				if saved.DesiredState != domain.MachineStopped || saved.ForceStopID != op.ID || saved.BootIntent != nil {
					t.Fatalf("acknowledged stop = %+v", saved)
				}
			} else if saved.DesiredState != domain.MachineRunning || saved.BootIntent == nil || !saved.BootIntent.Force || saved.BootIntent.PowerOperationID != op.ID {
				t.Fatalf("acknowledged restart = %+v", saved)
			}
		})
	}
}
