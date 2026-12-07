// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

const restartRecoveryMachineID = "bb000000-0000-4000-8000-000000000021"

type restartRecoveryFixture struct {
	store             *state.Store
	stateDir          string
	runtime           *qemudry.Client
	scripted          *qemudry.ScriptedClient
	provider          *restartRecoveryBackend
	network           *restartRecoveryNetwork
	initialGeneration string
	initialState      domain.MachineState
	restartAccepted   bool
	force             bool
}

type restartRecoveryNetwork struct {
	mu         sync.Mutex
	active     bool
	attachment domain.NetworkAttachment
}

func newRestartRecoveryNetwork() *restartRecoveryNetwork {
	return &restartRecoveryNetwork{attachment: domain.NetworkAttachment{NICs: []domain.NICAttachment{{
		AttachmentID: "restart-attachment", Slot: 0, NetworkID: "restart-network",
		Tap: "vmtap-restart", NamespacePID: 42,
	}}}}
}

func (n *restartRecoveryNetwork) Prepare(ctx context.Context, _ domain.Machine) (domain.NetworkAttachment, error) {
	return action.DoValue(ctx, "prepare machine networking", func() (domain.NetworkAttachment, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.active = true
		return n.attachment, nil
	})
}

func (n *restartRecoveryNetwork) Release(ctx context.Context, _ domain.NetworkAttachment) error {
	return action.Do(ctx, "release machine networking", func() error {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.active = false
		return nil
	})
}

func (*restartRecoveryNetwork) Destroy(context.Context, domain.Network) error { return nil }

func (n *restartRecoveryNetwork) isActive() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.active
}

type restartRecoveryBackend struct {
	*qemubackend.Backend
	runtime *qemudry.Client
	kills   int
}

func (b *restartRecoveryBackend) Kill(ctx context.Context, machine domain.Machine) error {
	before, existed := b.runtime.Machines()[machine.ID]
	err := b.Backend.Kill(ctx, machine)
	after := b.runtime.Machines()[machine.ID]
	if existed && before.State != toolqemu.RuntimeStopped && after.State == toolqemu.RuntimeStopped {
		b.kills++
	}
	return err
}

func newRestartRecoveryFixture(t *testing.T) *restartRecoveryFixture {
	t.Helper()
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	machine := domain.Machine{
		ID: restartRecoveryMachineID, Name: "node", DiskPath: "/images/node.qcow2",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, State: domain.MachineStopped,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := qemudry.New(t.TempDir())
	scripted := qemudry.NewScripted(runtime, qemudry.ResponseScript{})
	provider := &restartRecoveryBackend{Backend: qemubackend.NewWithClient(scripted), runtime: runtime}
	network := newRestartRecoveryNetwork()
	fixture := &restartRecoveryFixture{
		store: store, stateDir: stateDir, runtime: runtime, scripted: scripted, provider: provider, network: network,
	}
	t.Cleanup(func() {
		if fixture.store != nil {
			if err := fixture.store.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	resources := lifecycle.NewMachineService(store, nil, provider, network)
	started, err := resources.Start(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.initialGeneration = started.Runtime.Generation
	fixture.initialState = started.State
	return fixture
}

func (f *restartRecoveryFixture) resources() lifecycle.MachineService {
	return lifecycle.NewMachineService(f.store, nil, f.provider, f.network)
}

func (f *restartRecoveryFixture) reconcile(ctx context.Context) error {
	resources := f.resources()
	return resources.RecoverAll(ctx)
}

func (f *restartRecoveryFixture) service() MachineService {
	resources := f.resources()
	return NewMachineService(MachineServiceConfig{
		RestartResolved: resources.Restart,
	})
}

func TestMachineRestartReconcilesAfterCancellationAtEveryAction(t *testing.T) {
	for _, test := range []struct {
		name     string
		force    bool
		frozen   bool
		shutdown string
	}{
		{name: "running-graceful", shutdown: "request QEMU shutdown"},
		{name: "running-forced", force: true, shutdown: "force QEMU stop"},
		{name: "frozen-graceful", frozen: true, shutdown: "request QEMU shutdown"},
		{name: "frozen-forced", force: true, frozen: true, shutdown: "force QEMU stop"},
	} {
		t.Run(test.name, func(t *testing.T) {
			wantPlan := []string{"update machine state", "update machine state"}
			if test.frozen && !test.force {
				wantPlan = append(wantPlan, "resume QEMU execution")
			}
			wantPlan = append(wantPlan,
				test.shutdown, "release machine networking", "update machine state",
				"prepare machine networking", "update machine state", "update machine state",
				"launch machine runtime", "start QEMU process", "complete accepted boot",
			)
			recoverymatrix.Exercise(t, recoverymatrix.Scenario[*restartRecoveryFixture]{
				New: func(t *testing.T) *restartRecoveryFixture {
					fixture := newRestartRecoveryFixture(t)
					fixture.force = test.force
					if test.frozen {
						frozen, err := fixture.resources().Freeze(t.Context(), restartRecoveryMachineID)
						if err != nil {
							t.Fatal(err)
						}
						fixture.initialState = frozen.State
					}
					return fixture
				},
				AttemptTimeout:  5 * time.Second,
				CancelAtActions: true,
				Run: func(ctx context.Context, fixture *restartRecoveryFixture) error {
					_, err := fixture.service().Restart(ctx, RestartMachineRequest{Target: restartRecoveryMachineID, Force: fixture.force})
					return err
				},
				Recover: func(ctx context.Context, fixture *restartRecoveryFixture) error {
					// A later daemon reconciliation receives no copy of the original request.
					// The database and independently observed QEMU state are its only inputs.
					return fixture.reconcile(ctx)
				},
				BeforeRecover: func(t *testing.T, fixture *restartRecoveryFixture) {
					machine, err := fixture.store.Resolve(t.Context(), restartRecoveryMachineID)
					if err != nil {
						t.Fatal(err)
					}
					fixture.restartAccepted = machine.BootIntent != nil ||
						machine.Runtime != nil && machine.Runtime.Generation != fixture.initialGeneration
					if err := fixture.store.Close(); err != nil {
						t.Fatal(err)
					}
					fixture.store, err = state.New(fixture.stateDir)
					if err != nil {
						t.Fatal(err)
					}
				},
				Verify: func(t *testing.T, fixture *restartRecoveryFixture) {
					t.Helper()
					machine, err := fixture.store.Resolve(t.Context(), restartRecoveryMachineID)
					if err != nil {
						t.Fatal(err)
					}
					runtime, exists := fixture.runtime.Machines()[restartRecoveryMachineID]
					if machine.Runtime == nil || machine.Runtime.Phase != domain.RuntimeRunning || machine.BootIntent != nil ||
						!exists || runtime.Runtime.Generation != machine.Runtime.Generation || !fixture.network.isActive() {
						t.Fatalf("saved machine = %#v; QEMU runtime = %#v, present = %t", machine, runtime, exists)
					}
					if machine.Runtime.Generation == fixture.initialGeneration {
						wantRuntimeState := toolqemu.RuntimeRunning
						if fixture.initialState == domain.MachineFrozen {
							wantRuntimeState = toolqemu.RuntimePaused
						}
						if fixture.restartAccepted || machine.State != fixture.initialState || runtime.State != wantRuntimeState {
							t.Fatalf("unaccepted restart changed original machine: saved = %#v; QEMU runtime = %#v", machine, runtime)
						}
					} else if machine.State != domain.MachineRunning || runtime.State != toolqemu.RuntimeRunning {
						t.Fatalf("recovered restart did not run replacement: saved = %#v; QEMU runtime = %#v", machine, runtime)
					}
					if fixture.restartAccepted && machine.Runtime.Generation == fixture.initialGeneration {
						t.Fatalf("accepted restart retained original runtime generation %q", fixture.initialGeneration)
					}
					wantKills := 0
					if fixture.force && machine.Runtime.Generation != fixture.initialGeneration {
						wantKills = 1
					}
					if fixture.provider.kills != wantKills {
						t.Fatalf("restart recovery killed QEMU %d times, want %d original-runtime kills", fixture.provider.kills, wantKills)
					}
				},
				WantPlan: wantPlan,
			})
		})
	}
}

const orphanRecoveryMachineID = "5e8c7048-da98-4bce-b156-951424dea311"

type orphanRecoveryBackend struct {
	runtime domain.Runtime
	alive   bool
	kills   int
}

func newOrphanRecoveryBackend() *orphanRecoveryBackend {
	return &orphanRecoveryBackend{
		alive: true,
		runtime: domain.Runtime{
			Generation: "WhL25RTvHYHulqfqcAkplw", Phase: domain.RuntimeOrphaned,
			PIDFile: "/run/user/1776708213/vm/5e8c7048-da98-4bce-b156-951424dea311/WhL25RTvHYHulqfqcAkplw/qemu.pid",
			QMPPath: "/run/user/1776708213/vm/5e8c7048-da98-4bce-b156-951424dea311/WhL25RTvHYHulqfqcAkplw/qmp.sock",
			PID:     2398190, ProcessStartTime: 73, HostBootID: "host-boot",
		},
	}
}

func (*orphanRecoveryBackend) Start(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	return nil, errors.New("unexpected orphan recovery start")
}

func (*orphanRecoveryBackend) Stop(context.Context, domain.Machine) error {
	return errors.New("unexpected orphan recovery graceful stop")
}

func (b *orphanRecoveryBackend) Kill(context.Context, domain.Machine) error {
	b.kills++
	return errors.New("reconciliation must not kill the surviving replacement runtime")
}

func (*orphanRecoveryBackend) Freeze(context.Context, domain.Machine) error {
	return errors.New("unexpected orphan recovery freeze")
}

func (*orphanRecoveryBackend) Unfreeze(context.Context, domain.Machine) error {
	return errors.New("unexpected orphan recovery unfreeze")
}

func (b *orphanRecoveryBackend) Alive(context.Context, domain.Machine) (bool, error) {
	return b.alive, nil
}

func (b *orphanRecoveryBackend) RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error) {
	if !b.alive {
		return domain.ProcessIdentity{}, false, nil
	}
	return domain.ProcessIdentity{
		PID: b.runtime.PID, StartTime: b.runtime.ProcessStartTime, HostBootID: b.runtime.HostBootID,
	}, true, nil
}

func (b *orphanRecoveryBackend) ObserveBoot(ctx context.Context, machine domain.Machine) (backend.BootObservation, error) {
	identity, alive, err := b.RuntimeIdentity(ctx, machine)
	if err != nil {
		return backend.BootObservation{}, err
	}
	state := backend.BootAbsent
	if alive {
		state = backend.BootExecuting
	}
	return backend.BootObservation{Identity: identity, State: state}, nil
}

func (*orphanRecoveryBackend) ResumeBoot(context.Context, domain.Machine, backend.StartOptions, func(context.Context) error) error {
	return errors.New("unexpected orphan recovery resume")
}

func (b *orphanRecoveryBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	if !b.alive {
		return nil, nil
	}
	return []backend.RuntimeDiscovery{{Runtime: b.runtime, Alive: true, LaunchPresent: true}}, nil
}

type orphanRecoveryFixture struct {
	store   *state.Store
	runtime *orphanRecoveryBackend
}

func newOrphanRecoveryFixture(t *testing.T) orphanRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.Add(t.Context(), domain.Machine{
		ID: orphanRecoveryMachineID, Name: "nico-local-dpf-dpu-2", State: domain.MachineStopped,
	}); err != nil {
		t.Fatal(err)
	}
	return orphanRecoveryFixture{store: store, runtime: newOrphanRecoveryBackend()}
}

func (f orphanRecoveryFixture) service() MachineService {
	return NewMachineService(MachineServiceConfig{

		ListResolved: f.store.List,
	})
}

func TestBackgroundRecoveryAdoptsStoppedOrphanAfterListWithoutKillingQEMU(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[orphanRecoveryFixture]{
		New:             newOrphanRecoveryFixture,
		CancelAtActions: true,
		Run: func(ctx context.Context, fixture orphanRecoveryFixture) error {
			// This fixture exercises the resource service directly; the separate
			// recovery call models a daemon pass without application preflight.
			if _, err := fixture.service().List(ctx, ListMachinesRequest{}); err != nil {
				return err
			}
			return lifecycle.NewMachineService(fixture.store, nil, fixture.runtime, nil).RecoverAll(ctx)
		},
		Verify: func(t *testing.T, fixture orphanRecoveryFixture) {
			t.Helper()
			machine, err := fixture.store.Resolve(t.Context(), orphanRecoveryMachineID)
			if err != nil {
				t.Fatal(err)
			}
			if machine.State != domain.MachineRunning || machine.Runtime == nil ||
				machine.Runtime.Generation != fixture.runtime.runtime.Generation ||
				machine.Runtime.PID != fixture.runtime.runtime.PID {
				t.Fatalf("machine after orphan recovery = %#v, want adopted running runtime", machine)
			}
			if !fixture.runtime.alive {
				t.Fatal("surviving replacement runtime was stopped during reconciliation")
			}
			if fixture.runtime.kills != 0 {
				t.Fatalf("reconciliation killed the surviving replacement runtime %d times", fixture.runtime.kills)
			}
		},
		WantPlan: []string{"update machine state", "record machine reconciliation"},
	})
}

func TestMachineStartRecoversRestartWhoseShutdownCompletesAtDeadline(t *testing.T) {
	fixture := newRestartRecoveryFixture(t)
	fixture.scripted.AddResponses(qemudry.ResponseScript{
		Stop: []qemudry.StopResponse{
			func(ctx context.Context, target toolqemu.Target, next func(context.Context, toolqemu.Target) error) error {
				<-ctx.Done()
				return errors.Join(ctx.Err(), next(context.WithoutCancel(ctx), target))
			},
		},
	})

	restartCtx, cancelRestart := context.WithTimeout(t.Context(), recoverymatrix.DefaultAttemptTimeout)
	_, restartErr := fixture.service().Restart(restartCtx, RestartMachineRequest{Target: restartRecoveryMachineID})
	cancelRestart()
	if !errors.Is(restartErr, context.DeadlineExceeded) {
		t.Fatalf("Restart() error = %v, want context deadline exceeded", restartErr)
	}
	if err := fixture.scripted.VerifyResponsesConsumed(); err != nil {
		t.Fatal(err)
	}

	stopped, err := fixture.store.Resolve(t.Context(), restartRecoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	runtime := fixture.runtime.Machines()[restartRecoveryMachineID]
	if stopped.State != domain.MachineStopped || stopped.Runtime != nil || stopped.BootIntent == nil || runtime.State != toolqemu.RuntimeStopped {
		t.Errorf("after timed-out restart: saved machine = %#v; QEMU runtime = %#v", stopped, runtime)
	}

	reconcileCtx, cancelReconcile := context.WithTimeout(t.Context(), recoverymatrix.DefaultAttemptTimeout)
	if err := fixture.reconcile(reconcileCtx); err != nil {
		cancelReconcile()
		t.Fatalf("reconcile after timed-out restart: %v", err)
	}
	cancelReconcile()
	started, err := fixture.store.Resolve(t.Context(), restartRecoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	runtime = fixture.runtime.Machines()[restartRecoveryMachineID]
	if started.State != domain.MachineRunning || started.Runtime == nil || started.BootIntent != nil || runtime.State != toolqemu.RuntimeRunning {
		t.Fatalf("after restart reconciliation: saved machine = %#v; QEMU runtime = %#v", started, runtime)
	}
}
