// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

const stackDownDeadlineMachineID = "bb000000-0000-4000-8000-000000000022"

type vanishedPIDFileProcess struct{}

func (vanishedPIDFileProcess) Alive(string) (bool, error) { return false, nil }

func (vanishedPIDFileProcess) Wait(context.Context, string) error { return nil }

type acceptingControlMonitor struct {
	commands []string
}

func (m *acceptingControlMonitor) Execute(_ context.Context, _ string, command string) error {
	m.commands = append(m.commands, command)
	return nil
}

func (*acceptingControlMonitor) HumanMonitorCommand(context.Context, string, string) (string, error) {
	return "", nil
}

type durableIdentityProbe struct {
	identity runtimeprocess.Identity
	alive    bool
}

type stackDownDeadlineContext struct{ context.Context }

func (c stackDownDeadlineContext) Err() error {
	if c.Context.Err() == nil {
		return nil
	}
	return context.DeadlineExceeded
}

func newStackDownDeadlineContext(parent context.Context) (stackDownDeadlineContext, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	return stackDownDeadlineContext{Context: ctx}, cancel
}

func (p *durableIdentityProbe) Inspect(int) (runtimeprocess.Identity, error) {
	if !p.alive {
		return runtimeprocess.Identity{}, os.ErrNotExist
	}
	return p.identity, nil
}

// TestStackDownDoesNotDeleteMachineWhileQEMUIdentityRemainsAlive reproduces a
// teardown boundary where QEMU has removed its PID file but its durably saved
// process identity is still alive. Stack teardown must preserve the catalog
// and storage so a later stack down can finish cleanup.
func TestStackDownDoesNotDeleteMachineWhileQEMUIdentityRemainsAlive(t *testing.T) {
	const machineID = "bb000000-0000-4000-8000-000000000023"
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close stack-down recovery state: %v", err)
		}
	})
	machineDirectory := filepath.Join(store.Dir(), "machines", machineID)
	if err := os.MkdirAll(machineDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(machineDirectory, "disk.qcow2")
	if err := os.WriteFile(overlayPath, []byte("reproduction overlay"), 0o600); err != nil {
		t.Fatal(err)
	}

	identity := runtimeprocess.Identity{PID: 4242, StartTime: 77, HostBootID: "host-boot"}
	machine := domain.Machine{
		ID: machineID, Name: "node", Stack: "demo",
		DiskPath: overlayPath, Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
		State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			PIDFile: filepath.Join(t.TempDir(), "qemu.pid"), QMPPath: filepath.Join(t.TempDir(), "qmp.sock"),
			PID: identity.PID, ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID,
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	monitor := &acceptingControlMonitor{}
	probe := &durableIdentityProbe{identity: identity, alive: true}
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	client := &toolqemu.Live{
		RuntimeDir: filepath.Join(runtimeDir, "vm"),
		Monitor:    monitor, Process: vanishedPIDFileProcess{},
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{}, false, nil
		},
		InspectIdentity: probe.Inspect,
	}
	configTimeouts := vmdconfig.Default()
	configTimeouts.ForcedShutdownTimeout = 20 * time.Millisecond
	configTimeouts.RuntimeControlTimeout = 200 * time.Millisecond
	provider := qemubackend.NewWithClient(client, configTimeouts)
	machines := lifecycle.NewMachineService(store, nil, provider, nil, configTimeouts)
	stackRuntime := NewStackRuntime(StackRuntimeConfig{
		VMDConfig: configTimeouts, Store: store,
		KillMachine: machines.Kill, DestroyMachine: machines.Destroy,
	})
	stacks := vmstack.NewStackService(store, stackRuntime)
	application := stackApplication{config: StackServiceConfig{DownResolved: stacks.Down}}
	config := vmstack.Config{Name: "demo", VMs: map[string]vmstack.VMConfig{"node": {}}}

	_, downErr := application.down(t.Context(), config, vmstack.DownOptions{Force: true})
	if downErr == nil {
		t.Error("Down() error = nil, want live durable process identity to block teardown")
	}
	retained, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil {
		t.Errorf("machine after blocked stack down resolve error = %v, want retained registration", resolveErr)
	} else if retained.State != domain.MachineRunning || retained.Runtime == nil || retained.Runtime.PID != identity.PID {
		t.Errorf("machine after blocked stack down = %#v, want running registration with runtime identity", retained)
	}
	if _, err := os.Stat(overlayPath); err != nil {
		t.Errorf("machine storage after blocked stack down stat error = %v, want retained overlay", err)
	}
	if downErr == nil || resolveErr != nil {
		t.FailNow()
	}

	probe.alive = false
	if _, err := application.down(t.Context(), config, vmstack.DownOptions{Force: true}); err != nil {
		t.Fatalf("retry Down(): %v", err)
	}
	if len(monitor.commands) != 2 || monitor.commands[0] != "quit" || monitor.commands[1] != "quit" {
		t.Errorf("QEMU control commands = %v, want [quit quit]", monitor.commands)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Errorf("machine after recovered stack down resolve error = %v, want not found", err)
	}
	if _, err := os.Stat(machineDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("machine storage after recovered stack down stat error = %v, want not found", err)
	}
}

// TestStackDownRemovesQEMUOverlayWhenShutdownFinishesAtDeadline verifies that
// stack teardown continues after QEMU applies shutdown at the transition
// deadline and lifecycle durably records the machine as stopped.
func TestStackDownRemovesQEMUOverlayWhenShutdownFinishesAtDeadline(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close stack-down deadline state: %v", err)
		}
	})
	machineDirectory := filepath.Join(store.Dir(), "machines", stackDownDeadlineMachineID)
	if err := os.MkdirAll(machineDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(machineDirectory, "disk.qcow2")
	if err := os.WriteFile(overlayPath, []byte("reproduction overlay"), 0o600); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{
		ID: stackDownDeadlineMachineID, Name: "node", Stack: "demo",
		DiskPath: overlayPath, Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
		State: domain.MachineStopped,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	dryRuntime := qemudry.New(t.TempDir())
	scriptedRuntime := qemudry.NewScripted(dryRuntime, qemudry.ResponseScript{})
	provider := qemubackend.NewWithClient(scriptedRuntime)
	machines := lifecycle.NewMachineService(store, nil, provider, nil)
	if _, err := machines.Start(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}

	var expireTransition context.CancelFunc
	stackRuntime := NewStackRuntime(StackRuntimeConfig{
		Store: store,
		StopMachine: func(ctx context.Context, target string) (domain.Machine, error) {
			transitionCtx, cancelTransition := newStackDownDeadlineContext(ctx)
			expireTransition = cancelTransition
			defer cancelTransition()
			return machines.Stop(transitionCtx, target)
		},
		KillMachine:    machines.Kill,
		DestroyMachine: machines.Destroy,
	})
	stacks := vmstack.NewStackService(store, stackRuntime)
	config := vmstack.Config{Name: "demo", VMs: map[string]vmstack.VMConfig{"node": {}}}

	scriptedRuntime.AddResponses(qemudry.ResponseScript{
		Stop: []qemudry.StopResponse{
			func(ctx context.Context, target toolqemu.Target, next func(context.Context, toolqemu.Target) error) error {
				if expireTransition == nil {
					return errors.New("stack stop transition deadline is unavailable")
				}
				expireTransition()
				<-ctx.Done()
				return errors.Join(ctx.Err(), next(context.WithoutCancel(ctx), target))
			},
		},
		RuntimeState: []qemudry.RuntimeStateResponse{
			func(ctx context.Context, _ toolqemu.Target, _ func(context.Context, toolqemu.Target) (toolqemu.RuntimeState, error)) (toolqemu.RuntimeState, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return toolqemu.RuntimeStopped, nil
			},
		},
	})

	if _, err := stacks.Down(t.Context(), config, vmstack.DownOptions{}); err != nil {
		t.Fatalf("Down(): %v", err)
	}
	if err := scriptedRuntime.VerifyResponsesConsumed(); err != nil {
		t.Fatal(err)
	}

	observedRuntime := dryRuntime.Machines()[machine.ID]
	if observedRuntime.State != toolqemu.RuntimeStopped {
		t.Fatalf("QEMU runtime after stack down = %#v, want stopped", observedRuntime)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("machine after stack down resolve error = %v, want not found", err)
	}
	if _, err := os.Stat(machineDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("machine storage after stack down stat error = %v, want not found", err)
	}
}

// Forced teardown is the documented recovery path after a checkpoint boot
// fails. It must not attempt to replay that boot before deleting the stack.
func TestStackDownForceRemovesInterruptedCheckpointRestore(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmtStackCleanupCase(registered, true), func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			const id = "bb000000-0000-4000-8000-000000000024"
			machine := domain.Machine{ID: id, Name: "node", Stack: "checkpoint", State: domain.MachineStopped,
				BootIntent: &domain.BootIntent{ID: "restore", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, RestoreExecution: "/saved/execution.bin", LeavePaused: true}}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			unrelated := domain.Machine{ID: "bb000000-0000-4000-8000-000000000025", Name: "other", Stack: "other", State: domain.MachineStopped}
			if err := store.Add(t.Context(), unrelated); err != nil {
				t.Fatal(err)
			}
			if registered {
				if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "checkpoint", Source: "/missing/stack.yaml", SourceDigest: "saved", MachineOrder: []string{"node"}}); err != nil {
					t.Fatal(err)
				}
			}
			machines := lifecycle.NewMachineService(store, nil, &stackOrphanBackend{killed: true}, nil)
			runtime := NewStackRuntime(StackRuntimeConfig{Store: store, KillMachine: machines.Kill, DestroyMachine: machines.Destroy})
			stacks := vmstack.NewStackService(store, runtime)
			s := stackApplication{config: StackServiceConfig{DownResolved: stacks.Down, DownRegisteredResolved: stacks.DownRegistered}}
			var err error
			if registered {
				_, err = s.downRegistered(t.Context(), StackTargetRequest{Name: "checkpoint", Force: true})
			} else {
				_, err = s.down(t.Context(), vmstack.Config{Name: "checkpoint", VMs: map[string]vmstack.VMConfig{"node": {}}}, vmstack.DownOptions{Force: true})
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Resolve(t.Context(), id); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("partial restore remains: %v", err)
			}
			if _, err := store.Resolve(t.Context(), unrelated.ID); err != nil {
				t.Fatalf("unrelated machine changed: %v", err)
			}
			if registered {
				if _, err := store.StackRegistration(t.Context(), "checkpoint"); !errors.Is(err, identifier.ErrNotFound) {
					t.Fatalf("stack registration remains: %v", err)
				}
			}
		})
	}
}

// The backend starts with an orphan process whose locator is absent from the
// catalog. Teardown must discover it before deciding that storage is unused.
type stackOrphanBackend struct {
	backend.VM
	discovered []backend.RuntimeDiscovery
	killed     bool
}

func (b *stackOrphanBackend) Alive(context.Context, domain.Machine) (bool, error) {
	return !b.killed, nil
}
func (b *stackOrphanBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	if b.killed {
		return nil, nil
	}
	return b.discovered, nil
}
func (b *stackOrphanBackend) ObserveBoot(_ context.Context, m domain.Machine) (backend.BootObservation, error) {
	return backend.BootObservation{State: backend.BootExecuting, Identity: domain.ProcessIdentity{PID: m.Runtime.PID, StartTime: m.Runtime.ProcessStartTime, HostBootID: m.Runtime.HostBootID}}, nil
}
func (*stackOrphanBackend) ResumeBoot(context.Context, domain.Machine, backend.StartOptions, func(context.Context) error) error {
	return errors.New("unexpected boot replay")
}
func (b *stackOrphanBackend) Kill(_ context.Context, m domain.Machine) error {
	if m.Runtime == nil || m.Runtime.PID != 4242 {
		return errors.New("orphan identity was not recovered")
	}
	b.killed = true
	return nil
}

func TestForcedStackDownDiscoversOrphanBeforeDeletingStorage(t *testing.T) {
	for _, registered := range []bool{false, true} {
		for _, ambiguous := range []bool{false, true} {
			name := fmtStackCleanupCase(registered, true)
			if ambiguous {
				name += "/ambiguous"
			} else {
				name += "/live"
			}
			t.Run(name, func(t *testing.T) {
				store := state.MustNew(t.TempDir())
				t.Cleanup(func() {
					if err := store.Close(); err != nil {
						t.Error(err)
					}
				})
				const id = "bb000000-0000-4000-8000-000000000026"
				directory := filepath.Join(store.Dir(), "machines", id)
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
				disk := filepath.Join(directory, "disk.qcow2")
				if err := os.WriteFile(disk, []byte("retained storage"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := store.Add(t.Context(), domain.Machine{ID: id, Name: "node", Stack: "orphan", State: domain.MachineStopped, DiskPath: disk}); err != nil {
					t.Fatal(err)
				}
				if registered {
					if err := store.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "orphan", Source: "/missing/stack.yaml", SourceDigest: "saved", MachineOrder: []string{"node"}}); err != nil {
						t.Fatal(err)
					}
				}
				found := backend.RuntimeDiscovery{Alive: true, Runtime: domain.Runtime{Generation: "generation", PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock", PID: 4242, ProcessStartTime: 73, HostBootID: "host"}}
				provider := &stackOrphanBackend{discovered: []backend.RuntimeDiscovery{found}}
				if ambiguous {
					provider.discovered = append(provider.discovered, found)
				}
				machines := lifecycle.NewMachineService(store, nil, provider, nil)
				stacks := vmstack.NewStackService(store, NewStackRuntime(StackRuntimeConfig{Store: store, KillMachine: machines.Kill, DestroyMachine: machines.Destroy}))
				s := stackApplication{config: StackServiceConfig{DownResolved: stacks.Down, DownRegisteredResolved: stacks.DownRegistered}}
				var err error
				if registered {
					_, err = s.downRegistered(t.Context(), StackTargetRequest{Name: "orphan", Force: true})
				} else {
					_, err = s.down(t.Context(), vmstack.Config{Name: "orphan", VMs: map[string]vmstack.VMConfig{"node": {}}}, vmstack.DownOptions{Force: true})
				}
				if ambiguous {
					if err == nil || provider.killed {
						t.Fatalf("ambiguous discovery allowed teardown: err=%v killed=%v", err, provider.killed)
					}
					if _, err := store.Resolve(t.Context(), id); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(disk); err != nil {
						t.Fatalf("live storage removed: %v", err)
					}
				} else {
					if err != nil || !provider.killed {
						t.Fatalf("orphan cleanup: err=%v killed=%v", err, provider.killed)
					}
					if _, err := store.Resolve(t.Context(), id); !errors.Is(err, identifier.ErrNotFound) {
						t.Fatalf("machine remains: %v", err)
					}
					if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("storage remains: %v", err)
					}
				}
			})
		}
	}
}

func fmtStackCleanupCase(registered, force bool) string {
	a, b := "manifest", "normal"
	if registered {
		a = "registered"
	}
	if force {
		b = "force"
	}
	return a + "/" + b
}
