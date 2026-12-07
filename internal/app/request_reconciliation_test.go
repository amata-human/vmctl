// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type requestRecoveryTrap struct {
	backend.VM
	observations int
}

func (b *requestRecoveryTrap) Alive(context.Context, domain.Machine) (bool, error) {
	b.observations++
	return false, errors.New("unrelated runtime recovery is unavailable")
}

func TestRequestsIsolateUnrelatedReconciliationFailures(t *testing.T) {
	for _, daemonRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "daemon"}[daemonRequest], func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			machine := domain.Machine{ID: "broken-runtime", Name: "node", Stack: "lab", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/unavailable/qemu.pid"}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			runtimeBackend := &requestRecoveryTrap{}
			runtime, err := NewRuntimeFactory(RuntimeDependencies{Backend: runtimeBackend})(t.Context(), Scope{StateDir: directory, DaemonRequest: daemonRequest})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			for name, request := range map[string]func() error{
				"list machines": func() error { _, err := runtime.Machines.List(t.Context(), ListMachinesRequest{}); return err },
				"start machine": func() error {
					_, err := runtime.Machines.Start(t.Context(), StartMachineRequest{Target: machine.Name})
					return err
				},
				"inspect machine": func() error {
					_, err := runtime.Machines.Inspect(t.Context(), MachineTargetRequest{Target: machine.ID})
					return err
				},
				"inspect exact machine": func() error {
					for _, target := range []string{machine.Name, machine.ID} {
						response, err := runtime.Machines.InspectExact(t.Context(), MachineTargetRequest{Target: target})
						if err != nil {
							return err
						}
						if response.Machine.ID != machine.ID {
							return fmt.Errorf("inspect %s returned %s", target, response.Machine.ID)
						}
					}
					return nil
				},
				"list images":   func() error { _, err := runtime.Images.List(t.Context(), ListImagesRequest{}); return err },
				"list networks": func() error { _, err := runtime.Networks.List(t.Context(), ListNetworksRequest{}); return err },
				"list stack": func() error {
					_, err := runtime.Stacks.List(t.Context(), StackListRequest{Config: vmstack.Config{Name: "lab"}})
					return err
				},
			} {
				t.Run(name, func(t *testing.T) {
					runtimeBackend.observations = 0
					err := request()
					targeted := name == "start machine" || !daemonRequest && name == "list stack"
					if (err != nil) != targeted {
						t.Fatalf("targeted=%t error=%v", targeted, err)
					}
					wantObservations := 1
					if daemonRequest && name != "start machine" || name == "inspect machine" || name == "inspect exact machine" {
						wantObservations = 0
					}
					if runtimeBackend.observations != wantObservations {
						t.Fatalf("request performed %d maintenance observations", runtimeBackend.observations)
					}
				})
			}
		})
	}
}

func TestCanceledRequestDoesNotOpenRuntime(t *testing.T) {
	opened := false
	factory := NewRuntimeFactory(RuntimeDependencies{OpenStore: func(string, vmdconfig.VMDConfig) (*state.Store, func() error, error) {
		opened = true
		return nil, nil, errors.New("unexpected state access")
	}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := factory(ctx, Scope{StateDir: "/unopened"}); !errors.Is(err, context.Canceled) || opened {
		t.Fatalf("canceled runtime construction: opened=%t error=%v", opened, err)
	}
}

func TestRequestRecoveryOrdersFailuresBeforeTargetAndOperation(t *testing.T) {
	for _, targetFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "target succeeds", true: "target fails"}[targetFails], func(t *testing.T) {
			failure := errors.New("recovery failed")
			var calls []string
			item := func(name string, selected bool, err error) recoveryItem {
				return recoveryItem{selected, func(context.Context) error { calls = append(calls, name); return err }}
			}
			var targetErr error
			if targetFails {
				targetErr = failure
			}
			// Put the target first in inventory to prove it is deferred until all unrelated work.
			items := []recoveryItem{item("target", true, targetErr), item("broken unrelated", false, failure), item("healthy unrelated", false, nil)}
			err := runRequestRecovery(t.Context(), items, time.Second)
			if err == nil {
				calls = append(calls, "operation")
			}
			want := []string{"broken unrelated", "healthy unrelated", "target"}
			if !targetFails {
				want = append(want, "operation")
			}
			if !reflect.DeepEqual(calls, want) || (targetFails && !errors.Is(err, failure)) || (!targetFails && err != nil) {
				t.Fatalf("calls=%v error=%v; want %v", calls, err, want)
			}
		})
	}
}

func TestRequestRecoveryMovesOnAfterUnrelatedTimeout(t *testing.T) {
	attempted := false
	err := runRequestRecovery(t.Context(), []recoveryItem{
		{false, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
		{true, func(context.Context) error { attempted = true; return nil }},
	}, time.Millisecond)
	if err != nil || !attempted {
		t.Fatalf("target attempted=%t error=%v", attempted, err)
	}
}

func TestRequestRecoveryCancellationStopsPass(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	attempted := false
	err := runRequestRecovery(ctx, []recoveryItem{
		{false, func(context.Context) error { cancel(); return context.Canceled }},
		{true, func(context.Context) error { attempted = true; return nil }},
	}, time.Second)
	if !errors.Is(err, context.Canceled) || attempted {
		t.Fatalf("target attempted=%t error=%v", attempted, err)
	}
}

// A failed kill lets the test inspect the durable force upgrade without touching
// a real hypervisor or deleting the pending teardown.
type teardownRecoveryBackend struct {
	backend.VM
	failure error
	kills   int
}

func (b *teardownRecoveryBackend) Kill(context.Context, domain.Machine) error {
	b.kills++
	return b.failure
}
func (b *teardownRecoveryBackend) Alive(context.Context, domain.Machine) (bool, error) {
	return true, nil
}

func TestStackDownForceReachesPendingTeardown(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(map[bool]string{false: "manifest", true: "registered"}[registered], func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			machine := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", State: domain.MachineStopped, Runtime: &domain.Runtime{Generation: "old-runtime"}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab"}); err != nil {
				t.Fatal(err)
			}
			if err := store.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab", Machines: []string{machine.ID}}); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("kill failed")
			b := &teardownRecoveryBackend{failure: failure}
			runtime, err := NewRuntimeFactory(RuntimeDependencies{Backend: b})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			}()
			if registered {
				_, err = runtime.Stacks.DownRegistered(t.Context(), StackTargetRequest{Name: "lab", Force: true})
			} else {
				_, err = runtime.Stacks.Down(t.Context(), vmstack.Config{Name: "lab"}, vmstack.DownOptions{Force: true})
			}
			if !errors.Is(err, failure) || b.kills != 1 {
				t.Fatalf("kill calls=%d error=%v", b.kills, err)
			}
			check := state.MustNew(directory)
			defer func() {
				if err := check.Close(); err != nil {
					t.Error(err)
				}
			}()
			plan, err := check.StackTeardown(t.Context(), "lab")
			if err != nil || !plan.Force {
				t.Fatalf("pending plan=%+v error=%v", plan, err)
			}
		})
	}
}

func TestStackStopReconcilesOnlySelectedMachinesFatally(t *testing.T) {
	for _, selectedFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "broken sibling", true: "broken selected machine"}[selectedFails], func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			for _, name := range []string{"selected", "sibling"} {
				if err := store.Add(t.Context(), domain.Machine{ID: name + "-id", Name: name, Stack: "lab", State: domain.MachineStopped}); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("recovery unavailable")
			var calls []string
			runtime, err := NewRuntimeFactory(RuntimeDependencies{MachineRecovery: func(*state.Store) func(context.Context, string) error {
				return func(_ context.Context, id string) error {
					calls = append(calls, id)
					if id == "sibling-id" || selectedFails {
						return failure
					}
					return nil
				}
			}})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			}()
			_, err = runtime.Stacks.Stop(t.Context(), vmstack.Config{Name: "lab", VMs: map[string]vmstack.VMConfig{"selected": {}, "sibling": {}}}, []string{"selected"})
			if (err != nil) != selectedFails {
				t.Fatalf("selected fails=%t error=%v", selectedFails, err)
			}
			if selectedFails && !errors.Is(err, failure) {
				t.Fatalf("lost recovery cause: %v", err)
			}
			if !reflect.DeepEqual(calls, []string{"sibling-id", "selected-id"}) {
				t.Fatalf("recovery order=%v", calls)
			}
		})
	}
}

type cleanupDiscoveryBackend struct {
	backend.VM
	discovered   []backend.RuntimeDiscovery
	discoveryErr error
	kills        int
	killErr      error
}

func (b *cleanupDiscoveryBackend) Alive(context.Context, domain.Machine) (bool, error) {
	return true, nil
}
func (b *cleanupDiscoveryBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	return b.discovered, b.discoveryErr
}
func (b *cleanupDiscoveryBackend) Kill(_ context.Context, m domain.Machine) error {
	b.kills++
	if m.Runtime == nil || m.Runtime.Generation != "survivor" {
		return errors.New("kill lost runtime identity")
	}
	if b.killErr != nil {
		return b.killErr
	}
	b.discovered = nil
	return nil
}
func (b *cleanupDiscoveryBackend) OpenConsole(domain.Machine) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("restore interrupted\n")), nil
}
func cleanupDiscoveredRuntime() domain.Runtime {
	return domain.Runtime{Generation: "survivor", Phase: domain.RuntimeRunning, PID: 4242, ProcessStartTime: 73, HostBootID: "boot", PIDFile: "/unused/qemu.pid", QMPPath: "/unused/qmp.sock"}
}

func TestStackDownProtectsDiscoveredRuntimeStorage(t *testing.T) {
	for _, force := range []bool{false, true} {
		for _, uncertain := range []bool{false, true} {
			t.Run(fmt.Sprintf("force=%t/uncertain=%t", force, uncertain), func(t *testing.T) {
				directory := t.TempDir()
				store := state.MustNew(directory)
				m := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", State: domain.MachineStopped}
				if err := store.Add(t.Context(), m); err != nil {
					t.Fatal(err)
				}
				if err := store.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab", Machines: []string{m.ID}}); err != nil {
					t.Fatal(err)
				}
				disk := filepath.Join(directory, "machines", m.ID, "disk")
				if err := os.MkdirAll(filepath.Dir(disk), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(disk, []byte("live guest disk"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				b := &cleanupDiscoveryBackend{discovered: []backend.RuntimeDiscovery{{Alive: true, Runtime: cleanupDiscoveredRuntime()}}}
				if uncertain {
					b.discoveryErr = errors.New("runtime discovery unavailable")
				}
				runtime, err := NewRuntimeFactory(RuntimeDependencies{Backend: b})(t.Context(), Scope{StateDir: directory})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := runtime.Close(); err != nil {
						t.Error(err)
					}
				}()
				_, err = runtime.Stacks.Down(t.Context(), vmstack.Config{Name: "lab"}, vmstack.DownOptions{Force: force})
				if force && !uncertain {
					if err != nil || b.kills != 1 {
						t.Fatalf("kills=%d error=%v", b.kills, err)
					}
					if _, err := os.Stat(disk); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("disk still present: %v", err)
					}
				} else {
					if err == nil || b.kills != 0 {
						t.Fatalf("unsafe deletion: kills=%d error=%v", b.kills, err)
					}
					if _, err := os.Stat(disk); err != nil {
						t.Fatalf("live/uncertain disk removed: %v", err)
					}
					if !force && !uncertain {
						want := "machine cannot be destroyed while a discovered runtime is running\n  machine: node\n  runtime generation: survivor\n  hint: retry deletion with force to terminate the discovered runtime"
						if err.Error() != want {
							t.Fatalf("diagnostic=%q want=%q", err.Error(), want)
						}
					}
				}
			})
		}
	}
}

func TestRepairAndDiagnosticCommandsBypassBrokenTargetRecovery(t *testing.T) {
	for _, operation := range []string{"inspect", "inspect exact", "logs", "kill", "destroy", "force restart"} {
		t.Run(operation, func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			m := domain.Machine{ID: "node-id", Name: "node", State: domain.MachineStopped, Runtime: ptrCleanupRuntime(), BootIntent: &domain.BootIntent{ID: "restore", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, RestoreExecution: "interrupted"}}
			if operation == "force restart" {
				m.State = domain.MachineRunning
				m.BootIntent = &domain.BootIntent{ID: "restart", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, OriginalGeneration: "survivor"}
			}
			if err := store.Add(t.Context(), m); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			failure := errors.New("identity checked kill failed")
			b := &cleanupDiscoveryBackend{killErr: failure}
			runtime, err := NewRuntimeFactory(RuntimeDependencies{Backend: b})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			}()
			switch operation {
			case "inspect":
				_, err = runtime.Machines.Inspect(t.Context(), MachineTargetRequest{Target: m.ID})
			case "inspect exact":
				_, err = runtime.Machines.InspectExact(t.Context(), MachineTargetRequest{Target: m.ID})
			case "logs":
				var response MachineLogsResponse
				response, err = runtime.Machines.Logs(t.Context(), MachineTargetRequest{Target: m.ID})
				if err == nil {
					if closeErr := response.Console.Close(); closeErr != nil {
						t.Fatal(closeErr)
					}
				}
			case "kill":
				_, err = runtime.Machines.Kill(t.Context(), MachineTargetRequest{Target: m.ID})
			case "destroy":
				_, err = runtime.Machines.Destroy(t.Context(), DestroyMachinesRequest{Targets: []string{m.ID}, Force: true})
			case "force restart":
				_, err = runtime.Machines.Restart(t.Context(), RestartMachineRequest{Target: m.ID, Force: true})
			}
			if operation == "kill" || operation == "destroy" || operation == "force restart" {
				if !errors.Is(err, failure) || b.kills != 1 {
					t.Fatalf("did not reach termination: kills=%d error=%v", b.kills, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
func ptrCleanupRuntime() *domain.Runtime { r := cleanupDiscoveredRuntime(); return &r }

func TestSelectedMachineRecoveryPrecedesAttachedAnchor(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			if err := store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "net", NamespacePID: 4242}); err != nil {
				t.Fatal(err)
			}
			if err := store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", State: domain.MachineStopped, NICs: []domain.MachineNIC{{NetworkID: "network-id"}}}); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			var calls []string
			failure := errors.New("uncertain runtime")
			anchorFailure := errors.New("attached anchor unavailable")
			runtime, err := NewRuntimeFactory(RuntimeDependencies{
				MachineRecovery: func(*state.Store) func(context.Context, string) error {
					return func(context.Context, string) error {
						calls = append(calls, "machine")
						if failed {
							return failure
						}
						return nil
					}
				},
				ReconcileNetworkAnchor: func(*state.Store) func(context.Context, string) error {
					return func(context.Context, string) error { calls = append(calls, "anchor"); return anchorFailure }
				},
			})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			}()
			// Use a machine-target mutation that can finish without running a backend.
			// The recovery ordering itself is independent of the operation's state error.
			_, err = runtime.Machines.Freeze(t.Context(), MachineTargetRequest{Target: "node-id"})
			want := []string{"machine", "anchor"}
			if failed {
				want = []string{"machine"}
				if !errors.Is(err, failure) {
					t.Fatalf("error=%v", err)
				}
			}
			if !failed && !errors.Is(err, anchorFailure) {
				t.Fatalf("attached anchor failure was not fatal: %v", err)
			}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("calls=%v want=%v", calls, want)
			}
		})
	}
}

func (b *cleanupDiscoveryBackend) ObserveBoot(_ context.Context, m domain.Machine) (backend.BootObservation, error) {
	r := m.Runtime
	return backend.BootObservation{State: backend.BootExecuting, Identity: domain.ProcessIdentity{PID: r.PID, StartTime: r.ProcessStartTime, HostBootID: r.HostBootID}}, nil
}
func (b *cleanupDiscoveryBackend) ResumeBoot(context.Context, domain.Machine, backend.StartOptions, func(context.Context) error) error {
	return errors.New("unexpected resume")
}

func TestStackDownPreservesDiscoveredRuntimeAfterFailedKill(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	m := domain.Machine{ID: "node-id", Name: "node", Stack: "lab", State: domain.MachineStopped}
	if err := store.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginStackTeardown(t.Context(), domain.StackTeardown{Stack: "lab", Machines: []string{m.ID}}); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(directory, "machines", m.ID, "disk")
	if err := os.MkdirAll(filepath.Dir(disk), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disk, []byte("guest storage"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("termination could not be confirmed")
	b := &cleanupDiscoveryBackend{killErr: failure, discovered: []backend.RuntimeDiscovery{{Alive: true, Runtime: cleanupDiscoveredRuntime()}}}
	runtime, err := NewRuntimeFactory(RuntimeDependencies{Backend: b})(t.Context(), Scope{StateDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	}()
	_, err = runtime.Stacks.Down(t.Context(), vmstack.Config{Name: "lab"}, vmstack.DownOptions{Force: true})
	if !errors.Is(err, failure) || b.kills != 1 {
		t.Fatalf("kills=%d error=%v", b.kills, err)
	}
	response, err := runtime.Machines.Inspect(t.Context(), MachineTargetRequest{Target: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.Runtime == nil || response.Machine.Runtime.Generation != "survivor" || response.Machine.Runtime.Phase != domain.RuntimeCleaning {
		t.Fatalf("cleanup locator lost: %+v", response.Machine)
	}
	if _, err := os.Stat(disk); err != nil {
		t.Fatalf("uncertain guest storage removed: %v", err)
	}
}

func (b *cleanupDiscoveryBackend) Stop(context.Context, domain.Machine) error {
	return errors.New("unexpected graceful shutdown before the force request")
}

func TestUnrelatedMachineFailurePreservesSelectedAnchorValidation(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			ip := ipdry.New()
			pid, err := ip.StartNamespace(t.Context(), "network-id")
			if err != nil {
				t.Fatal(err)
			}
			identity := uint64(pid)
			if conflict {
				identity++
			}
			network := domain.Network{ID: "network-id", Name: "net", NamespacePID: pid, NamespaceProcessStartTime: identity, NamespaceHostBootID: "dry-run-host-boot"}
			if err := store.AddNetwork(t.Context(), network); err != nil {
				t.Fatal(err)
			}
			if err := store.Add(t.Context(), domain.Machine{ID: "broken", Name: "broken", State: domain.MachineStopped}); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			cleanupCalls := 0
			validationCalls := 0
			runtime, err := NewRuntimeFactory(RuntimeDependencies{
				MachineRecovery: func(*state.Store) func(context.Context, string) error {
					return func(context.Context, string) error { return errors.New("interrupted unrelated restore") }
				},
				ReconcileNetworkAnchor: func(s *state.Store) func(context.Context, string) error {
					return func(ctx context.Context, id string) error {
						cleanupCalls++
						return (reconcile.AnchorReconciler{Store: s, IP: ip}).ReconcileNetwork(ctx, id)
					}
				},
				ValidateNetworkAnchor: func(s *state.Store) func(context.Context, string) error {
					return func(ctx context.Context, id string) error {
						validationCalls++
						return (reconcile.AnchorReconciler{Store: s, IP: ip}).ValidateNetwork(ctx, id)
					}
				},
			})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			}()
			_, err = runtime.Networks.Inspect(t.Context(), NetworkTargetRequest{Target: "network-id"})
			if conflict {
				if err == nil || !strings.Contains(err.Error(), "identity does not match") {
					t.Fatalf("selected anchor error was not fatal: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if cleanupCalls != 0 || validationCalls != 1 {
				t.Fatalf("cleanup=%d validation=%d", cleanupCalls, validationCalls)
			}
			if !ip.Namespaces()[pid].Alive {
				t.Fatal("uncertain consumer anchor was stopped")
			}
		})
	}
}
