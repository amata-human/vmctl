// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	qemuimgdry "github.com/NVIDIA/vmctl/internal/clients/qemuimg/dryrun"
	"github.com/NVIDIA/vmctl/internal/disk"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

const recoveryMachineID = "bb000000-0000-4000-8000-000000000020"

type createRecoveryFixture struct {
	store   *state.Store
	disks   *qemuimgdry.Client
	service MachineService
	request CreationRequest
}

func newCreateRecoveryFixture(t *testing.T) createRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	imagePath := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(imagePath, []byte("base image"), 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{
		ID: "aa000000-0000-4000-8000-000000000020", Tag: "base", DiskPath: imagePath,
		Format: "qcow2", Arch: "x86_64", CreatedAt: time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC),
	}
	if err := store.AddImage(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	image, err := store.ResolveImage(t.Context(), image.Tag)
	if err != nil {
		t.Fatal(err)
	}
	disks := qemuimgdry.New()
	return createRecoveryFixture{
		store: store, disks: disks,
		service: NewMachineService(store, disk.NewCloner(disks), nil, nil),
		request: CreationRequest{
			Machine: domain.Machine{
				ID: recoveryMachineID, Name: "node", Image: image.Tag,
				BackingImageID: image.ID, BackingImageHash: image.Hash,
				Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, State: domain.MachineStopped,
			},
			Image: &image,
		},
	}
}

func TestMachineCreateRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[createRecoveryFixture]{
		New: newCreateRecoveryFixture,
		Run: func(ctx context.Context, fixture createRecoveryFixture) error {
			_, err := fixture.service.Create(ctx, fixture.request)
			return err
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, state.ErrNameExists) },
		Verify: func(t *testing.T, fixture createRecoveryFixture) {
			t.Helper()
			machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
			if err != nil {
				t.Fatal(err)
			}
			expectedDisk := filepath.Join(fixture.store.Dir(), "machines", recoveryMachineID, "disk.qcow2")
			if machine.State != domain.MachineStopped || machine.DiskPath != expectedDisk {
				t.Fatalf("machine = %#v", machine)
			}
			if _, exists := fixture.disks.Artifacts()[expectedDisk]; !exists {
				t.Fatalf("QEMU image overlay %q is absent", expectedDisk)
			}
		},
		WantPlan: []string{"create machine storage directory", "create QEMU image overlay", "add machine state"},
	})
}

type startRecoveryFixture struct {
	store   *state.Store
	runtime *qemudry.Client
	service MachineService
}

func newStartRecoveryFixture(t *testing.T) startRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: recoveryMachineID, Name: "node", DiskPath: "/images/node.qcow2",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, State: domain.MachineStopped,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := qemudry.New(t.TempDir())
	service := NewMachineService(store, nil, qemubackend.NewWithClient(runtime), nil)
	return startRecoveryFixture{store: store, runtime: runtime, service: service}
}

func TestMachineStartRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[startRecoveryFixture]{
		New: newStartRecoveryFixture,
		Run: func(ctx context.Context, fixture startRecoveryFixture) error {
			_, err := fixture.service.Start(ctx, recoveryMachineID)
			return err
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, ErrInvalidState) },
		Verify: func(t *testing.T, fixture startRecoveryFixture) {
			t.Helper()
			machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
			if err != nil {
				t.Fatal(err)
			}
			runtime, exists := fixture.runtime.Machines()[recoveryMachineID]
			if machine.State != domain.MachineRunning || machine.Runtime == nil || !exists || runtime.State != toolqemu.RuntimeRunning {
				t.Fatalf("saved machine = %#v; QEMU runtime = %#v, present = %t", machine, runtime, exists)
			}
		},
		WantPlan: []string{
			"update machine state", "update machine state", "update machine state",
			"launch machine runtime", "start QEMU process", "complete accepted boot",
		},
	})
}

type imageBootRecoveryFixture struct {
	startRecoveryFixture
	wantNetwork bool
}

func TestImageNetworkBootSelectionSurvivesStartRecovery(t *testing.T) {
	for _, test := range []struct {
		name    string
		pending bool
	}{
		{name: "initial network request", pending: true},
		{name: "consumed image preference"},
	} {
		for _, cancel := range []bool{false, true} {
			mode := "failure"
			if cancel {
				mode = "cancellation"
			}
			t.Run(test.name+"/"+mode, func(t *testing.T) {
				recoverymatrix.Exercise(t, recoverymatrix.Scenario[*imageBootRecoveryFixture]{
					New: func(t *testing.T) *imageBootRecoveryFixture {
						fixture := imageBootRecoveryFixture{startRecoveryFixture: newStartRecoveryFixture(t), wantNetwork: test.pending}
						t.Cleanup(func() {
							if err := fixture.store.Close(); err != nil {
								t.Error(err)
							}
						})
						if _, err := fixture.store.Update(t.Context(), recoveryMachineID, func(machine *domain.Machine) error {
							machine.BootOnceNetwork = true
							machine.BootSetting = testNetworkSetting(test.pending)
							return nil
						}); err != nil {
							t.Fatal(err)
						}
						return &fixture
					},
					Run: func(ctx context.Context, fixture *imageBootRecoveryFixture) error {
						_, err := fixture.service.Start(ctx, recoveryMachineID)
						return err
					},
					BeforeRecover: func(t *testing.T, fixture *imageBootRecoveryFixture) {
						machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
						if err != nil {
							t.Fatal(err)
						}
						// Cancellation after the running-state commit can clean up
						// QEMU. That committed launch already consumed the request,
						// so the next launch must use disk after reconciliation.
						if machine.State == domain.MachineRunning && fixture.runtime.Machines()[recoveryMachineID].State == toolqemu.RuntimeStopped {
							fixture.wantNetwork = false
						}
						directory := fixture.store.Dir()
						if err := fixture.store.Close(); err != nil {
							t.Fatal(err)
						}
						store, err := state.New(directory)
						if err != nil {
							t.Fatal(err)
						}
						fixture.store = store
						fixture.service = NewMachineService(store, nil, qemubackend.NewWithClient(fixture.runtime), nil)
					},
					Recover: func(ctx context.Context, fixture *imageBootRecoveryFixture) error {
						if err := fixture.service.Recover(ctx, recoveryMachineID); err != nil {
							return err
						}
						machine, err := fixture.store.Resolve(ctx, recoveryMachineID)
						if err != nil {
							return err
						}
						if machine.State == domain.MachineRunning {
							return nil
						}
						_, err = fixture.service.Start(ctx, recoveryMachineID)
						return err
					},
					Verify: func(t *testing.T, fixture *imageBootRecoveryFixture) {
						machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
						if err != nil {
							t.Fatal(err)
						}
						runtime, exists := fixture.runtime.Machines()[recoveryMachineID]
						if !exists || runtime.State != toolqemu.RuntimeRunning || machine.State != domain.MachineRunning ||
							machine.Runtime == nil || machine.Runtime.Generation != runtime.Runtime.Generation {
							t.Fatalf("start did not converge after reopening state: machine=%#v runtime=%#v", machine, runtime)
						}
						if !machine.BootOnceNetwork || testPendingNetwork(machine) || runtime.Request.BootOnceNetwork != fixture.wantNetwork {
							t.Fatalf("recovery changed boot selection: image=%t pending=%t launch=%t, want image=true pending=false launch=%t",
								machine.BootOnceNetwork, testPendingNetwork(machine), runtime.Request.BootOnceNetwork, fixture.wantNetwork)
						}
					},
					CancelAtActions: cancel,
					AttemptTimeout:  5 * time.Second,
					WantPlan: []string{
						"update machine state", "update machine state", "update machine state", "launch machine runtime",
						"start QEMU process", "complete accepted boot",
					},
				})
			})
		}
	}
}

type runningCreateRecoveryFixture struct {
	createRecoveryFixture
	runtime *qemudry.Client
}

func newRunningCreateRecoveryFixture(t *testing.T) runningCreateRecoveryFixture {
	t.Helper()
	fixture := newCreateRecoveryFixture(t)
	runtime := qemudry.New(t.TempDir())
	fixture.service = NewMachineService(fixture.store, disk.NewCloner(fixture.disks), qemubackend.NewWithClient(runtime), nil)
	fixture.request.Start = true
	return runningCreateRecoveryFixture{createRecoveryFixture: fixture, runtime: runtime}
}

func TestMachineCreateRetainsAcceptedAmbiguousRuntimeForRecovery(t *testing.T) {
	discoveryFixture := newRunningCreateRecoveryFixture(t)
	discovery := recoverymatrix.NewRecorder()
	if _, err := discoveryFixture.service.Create(action.WithController(t.Context(), discovery), discoveryFixture.request); err != nil {
		t.Fatal(err)
	}
	startOccurrence := 0
	for _, event := range discovery.Events() {
		if event.Phase == recoverymatrix.Before && event.Description == "start QEMU process" {
			startOccurrence = event.Occurrence
			break
		}
	}
	if startOccurrence == 0 {
		t.Fatalf("start QEMU process action is absent from plan: %#v", discovery.Plan())
	}

	fixture := newRunningCreateRecoveryFixture(t)
	observationFailure := errors.New("QEMU start result could not be observed")
	fixture.runtime.AddFault(qemudry.Fault{
		Operation: toolqemu.OperationObserve, Occurrence: 1,
		Point: qemudry.BeforeEffect, Err: observationFailure,
	})
	injector := recoverymatrix.NewInjector(recoverymatrix.Injection{
		Occurrence: startOccurrence, Phase: recoverymatrix.After,
	})
	_, startErr := fixture.service.Create(action.WithController(t.Context(), injector), fixture.request)
	if !errors.Is(startErr, recoverymatrix.ErrInjected) || !errors.Is(startErr, observationFailure) {
		t.Fatalf("Create error = %v, want injected launch and observation failures", startErr)
	}

	machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || machine.Runtime == nil {
		t.Fatalf("accepted creation lost intent or runtime: %+v", machine)
	}
	generation := machine.Runtime.Generation
	if err := fixture.service.Recover(t.Context(), recoveryMachineID); err != nil {
		t.Fatal(err)
	}
	machine, err = fixture.store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if machine.State != domain.MachineRunning || machine.BootIntent != nil || machine.Runtime.Generation != generation {
		t.Fatalf("accepted creation did not adopt original runtime: %+v", machine)
	}
	if runtime := fixture.runtime.Machines()[recoveryMachineID]; runtime.State != toolqemu.RuntimeRunning {
		t.Fatalf("accepted runtime was destroyed: %+v", runtime)
	}
}

type transitionRecoveryCase struct {
	name        string
	prepare     func(*testing.T, startRecoveryFixture)
	run         func(context.Context, MachineService) error
	wantState   domain.MachineState
	wantRuntime toolqemu.RuntimeState
	wantPlan    []string
}

func TestMachineTransitionsRecoverAfterEveryDiscoveredAction(t *testing.T) {
	cases := []transitionRecoveryCase{
		{
			name: "stop",
			prepare: func(t *testing.T, fixture startRecoveryFixture) {
				startRecoveryMachine(t, fixture)
			},
			run: func(ctx context.Context, service MachineService) error {
				_, err := service.Stop(ctx, recoveryMachineID)
				return err
			},
			wantState: domain.MachineStopped, wantRuntime: toolqemu.RuntimeStopped,
			wantPlan: []string{"update machine state", "update machine state", "request QEMU shutdown", "update machine state"},
		},
		{
			name: "kill",
			prepare: func(t *testing.T, fixture startRecoveryFixture) {
				startRecoveryMachine(t, fixture)
			},
			run: func(ctx context.Context, service MachineService) error {
				_, err := service.Kill(ctx, recoveryMachineID)
				return err
			},
			wantState: domain.MachineStopped, wantRuntime: toolqemu.RuntimeStopped,
			wantPlan: []string{"update machine state", "update machine state", "force QEMU stop", "update machine state"},
		},
		{
			name: "freeze",
			prepare: func(t *testing.T, fixture startRecoveryFixture) {
				startRecoveryMachine(t, fixture)
			},
			run: func(ctx context.Context, service MachineService) error {
				_, err := service.Freeze(ctx, recoveryMachineID)
				return err
			},
			wantState: domain.MachineFrozen, wantRuntime: toolqemu.RuntimePaused,
			wantPlan: []string{"pause QEMU execution", "update machine state"},
		},
		{
			name: "unfreeze",
			prepare: func(t *testing.T, fixture startRecoveryFixture) {
				startRecoveryMachine(t, fixture)
				if _, err := fixture.service.Freeze(t.Context(), recoveryMachineID); err != nil {
					t.Fatal(err)
				}
			},
			run: func(ctx context.Context, service MachineService) error {
				_, err := service.Unfreeze(ctx, recoveryMachineID)
				return err
			},
			wantState: domain.MachineRunning, wantRuntime: toolqemu.RuntimeRunning,
			wantPlan: []string{"resume QEMU execution", "update machine state"},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			recoverymatrix.Exercise(t, recoverymatrix.Scenario[startRecoveryFixture]{
				New: func(t *testing.T) startRecoveryFixture {
					fixture := newStartRecoveryFixture(t)
					test.prepare(t, fixture)
					return fixture
				},
				Run: func(ctx context.Context, fixture startRecoveryFixture) error {
					return test.run(ctx, fixture.service)
				},
				AcceptRecoveryError: func(err error) bool { return errors.Is(err, ErrInvalidState) },
				Verify: func(t *testing.T, fixture startRecoveryFixture) {
					t.Helper()
					machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
					if err != nil {
						t.Fatal(err)
					}
					runtime, exists := fixture.runtime.Machines()[recoveryMachineID]
					if machine.State != test.wantState || !exists || runtime.State != test.wantRuntime {
						t.Fatalf("saved machine = %#v; QEMU runtime = %#v, present = %t", machine, runtime, exists)
					}
					if test.wantState == domain.MachineStopped && machine.Runtime != nil {
						t.Fatalf("stopped machine retained runtime: %#v", machine.Runtime)
					}
					if test.wantState != domain.MachineStopped && machine.Runtime == nil {
						t.Fatal("active machine lost saved runtime")
					}
				},
				WantPlan: test.wantPlan,
			})
		})
	}
}

func startRecoveryMachine(t *testing.T, fixture startRecoveryFixture) {
	t.Helper()
	if _, err := fixture.service.Start(t.Context(), recoveryMachineID); err != nil {
		t.Fatal(err)
	}
}

type restartReconcileBackend struct {
	startEntered chan struct{}
	releaseStart chan struct{}
	releaseOnce  sync.Once
	kills        atomic.Int32
}

func (b *restartReconcileBackend) PrepareStart(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	return &domain.Runtime{
		Generation: "replacement-generation", Phase: domain.RuntimePrepared,
		PIDFile: "/runtime/replacement/qemu.pid", QMPPath: "/runtime/replacement/qmp.sock",
	}, nil
}

func (b *restartReconcileBackend) Start(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	close(b.startEntered)
	<-b.releaseStart
	return &domain.Runtime{
		Generation: "replacement-generation", Phase: domain.RuntimeRunning,
		PIDFile: "/runtime/replacement/qemu.pid", QMPPath: "/runtime/replacement/qmp.sock",
		PID: 4242, ProcessStartTime: 73, HostBootID: "host-boot",
	}, nil
}

func (*restartReconcileBackend) Stop(context.Context, domain.Machine) error { return nil }

func (b *restartReconcileBackend) Kill(context.Context, domain.Machine) error {
	b.kills.Add(1)
	return nil
}

func (*restartReconcileBackend) Freeze(context.Context, domain.Machine) error { return nil }

func (*restartReconcileBackend) Unfreeze(context.Context, domain.Machine) error { return nil }

func (b *restartReconcileBackend) release() {
	b.releaseOnce.Do(func() { close(b.releaseStart) })
}

type replacementRuntimeObserver struct{ kills atomic.Int32 }

func (o *replacementRuntimeObserver) Alive(context.Context, domain.Machine) (bool, error) {
	return true, nil
}

func (o *replacementRuntimeObserver) RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error) {
	return domain.ProcessIdentity{PID: 4242, StartTime: 73, HostBootID: "host-boot"}, true, nil
}

func (o *replacementRuntimeObserver) Kill(context.Context, domain.Machine) error {
	o.kills.Add(1)
	return nil
}

func TestForcedRestartSkipsConcurrentRuntimeReconciliationAcrossStores(t *testing.T) {
	directory := t.TempDir()
	restartStore := state.MustNew(directory)
	const concurrentReconciliations = 8
	reconcileStores := make([]*state.Store, concurrentReconciliations)
	for index := range reconcileStores {
		reconcileStores[index] = state.MustNew(directory)
	}
	t.Cleanup(func() {
		closeErrors := []error{restartStore.Close()}
		for _, store := range reconcileStores {
			closeErrors = append(closeErrors, store.Close())
		}
		if err := errors.Join(closeErrors...); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: recoveryMachineID, Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "original-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/original/qemu.pid", QMPPath: "/runtime/original/qmp.sock",
			PID: 4141, ProcessStartTime: 72, HostBootID: "host-boot",
		},
	}
	if err := restartStore.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &restartReconcileBackend{startEntered: make(chan struct{}), releaseStart: make(chan struct{})}
	defer runtime.release()
	service := NewMachineService(restartStore, nil, runtime, nil)
	restartDone := make(chan error, 1)
	go func() {
		_, err := service.Restart(t.Context(), machine.ID, true)
		restartDone <- err
	}()
	select {
	case <-runtime.startEntered:
	case <-time.After(time.Second):
		t.Fatal("forced restart did not reach the replacement runtime launch")
	}

	pending, err := reconcileStores[0].Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.State != domain.MachineStopped || pending.Runtime == nil || pending.Runtime.Phase != domain.RuntimeLaunching {
		t.Fatalf("machine while replacement launch is blocked = %#v, want stopped with launching runtime", pending)
	}

	observer := &replacementRuntimeObserver{}
	reconcileDone := make(chan error, concurrentReconciliations)
	for _, store := range reconcileStores {
		go func() {
			reconciler := newMachineRecovery(store, nil, observer)
			recovery := NewMachineService(store, nil, runtime, nil)
			reconciler.Restart = func(ctx context.Context, target string) error {
				_, err := recovery.ReconcileRestart(ctx, target)
				return err
			}
			reconcileDone <- reconciler.Reconcile(t.Context())
		}()
	}
	for range concurrentReconciliations {
		select {
		case err := <-reconcileDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("reconciliation did not skip the active forced restart")
		}
	}

	runtime.release()
	select {
	case err := <-restartDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("forced restart did not finish")
	}
	stored, err := restartStore.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != domain.MachineRunning || stored.Runtime == nil || stored.Runtime.Generation != "replacement-generation" {
		t.Fatalf("machine after forced restart and queued reconciliation = %#v, want running replacement runtime", stored)
	}
	if got := runtime.kills.Load(); got != 1 {
		t.Fatalf("lifecycle runtime kills = %d, want only the forced stop of the original runtime", got)
	}
	if got := observer.kills.Load(); got != 0 {
		t.Fatalf("reconciliation killed the replacement runtime %d times", got)
	}
}

type delayedRestartLaunchBackend struct {
	startEntered           chan struct{}
	startOnce              sync.Once
	starts                 atomic.Int32
	originalAlive          atomic.Bool
	launchPresent          atomic.Bool
	replacementAlive       atomic.Bool
	replacementRuntime     domain.Runtime
	publishPIDBeforeReturn bool
	noProcessAfterCancel   bool
	launchObservationError error
	kills                  atomic.Int32
}

func newDelayedRestartLaunchBackend() *delayedRestartLaunchBackend {
	backend := &delayedRestartLaunchBackend{
		startEntered: make(chan struct{}),
		replacementRuntime: domain.Runtime{
			Generation: "replacement-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/replacement/qemu.pid", QMPPath: "/runtime/replacement/qmp.sock",
			PID: 4242, ProcessStartTime: 73, HostBootID: "host-boot", BootID: "replacement-boot",
			NICs: []domain.RuntimeNIC{{
				AttachmentID: "replacement-attachment", Slot: 0, NetworkID: "replacement-network",
				Tap: "vmtap-replacement", NamespacePID: 42, Phase: domain.RuntimeNICAttached,
			}},
		},
	}
	backend.originalAlive.Store(true)
	return backend
}

func (b *delayedRestartLaunchBackend) PrepareStart(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	runtime := b.replacementRuntime
	runtime.NICs = append([]domain.RuntimeNIC(nil), b.replacementRuntime.NICs...)
	runtime.Phase = domain.RuntimePrepared
	runtime.PID = 0
	runtime.ProcessStartTime = 0
	runtime.HostBootID = ""
	runtime.NICs[0].Phase = domain.RuntimeNICPrepared
	return &runtime, nil
}

func (b *delayedRestartLaunchBackend) Start(ctx context.Context, _ domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions) (*domain.Runtime, error) {
	call := b.starts.Add(1)
	if call > 1 {
		b.launchPresent.Store(false)
		b.replacementAlive.Store(true)
		runtime := b.replacementRuntime
		return &runtime, nil
	}
	b.startOnce.Do(func() { close(b.startEntered) })
	<-ctx.Done()
	if b.publishPIDBeforeReturn {
		b.replacementAlive.Store(true)
	} else if !b.noProcessAfterCancel {
		b.launchPresent.Store(true)
	}
	return nil, ctx.Err()
}

func (b *delayedRestartLaunchBackend) Stop(_ context.Context, machine domain.Machine) error {
	if machine.Runtime != nil && machine.Runtime.Generation != b.replacementRuntime.Generation {
		b.originalAlive.Store(false)
	}
	return nil
}

func (b *delayedRestartLaunchBackend) Kill(_ context.Context, machine domain.Machine) error {
	b.kills.Add(1)
	if machine.Runtime != nil && machine.Runtime.Generation == b.replacementRuntime.Generation {
		b.launchPresent.Store(false)
		b.replacementAlive.Store(false)
	} else {
		b.originalAlive.Store(false)
	}
	return nil
}

func (*delayedRestartLaunchBackend) Freeze(context.Context, domain.Machine) error { return nil }

func (*delayedRestartLaunchBackend) Unfreeze(context.Context, domain.Machine) error { return nil }

func (b *delayedRestartLaunchBackend) Alive(_ context.Context, machine domain.Machine) (bool, error) {
	if machine.Runtime != nil && machine.Runtime.Generation != b.replacementRuntime.Generation {
		return b.originalAlive.Load(), nil
	}
	return b.replacementAlive.Load(), nil
}

func (b *delayedRestartLaunchBackend) RuntimeIdentity(_ context.Context, machine domain.Machine) (domain.ProcessIdentity, bool, error) {
	if machine.Runtime != nil && machine.Runtime.Generation != b.replacementRuntime.Generation {
		if !b.originalAlive.Load() {
			return domain.ProcessIdentity{}, false, nil
		}
		return domain.ProcessIdentity{
			PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID,
		}, true, nil
	}
	if !b.replacementAlive.Load() {
		return domain.ProcessIdentity{}, false, nil
	}
	return domain.ProcessIdentity{
		PID: b.replacementRuntime.PID, StartTime: b.replacementRuntime.ProcessStartTime, HostBootID: b.replacementRuntime.HostBootID,
	}, true, nil
}

func (b *delayedRestartLaunchBackend) RuntimeLaunchPresent(context.Context, domain.Machine) (bool, error) {
	return b.launchPresent.Load(), b.launchObservationError
}

var errDelayedLaunchIdentity = errors.New("launch has not published process identity")

func (b *delayedRestartLaunchBackend) ObserveBoot(ctx context.Context, machine domain.Machine) (backend.BootObservation, error) {
	identity, alive, err := b.RuntimeIdentity(ctx, machine)
	if err != nil {
		return backend.BootObservation{}, err
	}
	if alive {
		return backend.BootObservation{Identity: identity, State: backend.BootExecuting}, nil
	}
	present, err := b.RuntimeLaunchPresent(ctx, machine)
	if err != nil {
		return backend.BootObservation{}, err
	}
	if present {
		return backend.BootObservation{}, errDelayedLaunchIdentity
	}
	return backend.BootObservation{State: backend.BootAbsent}, nil
}

func (*delayedRestartLaunchBackend) ResumeBoot(context.Context, domain.Machine, backend.StartOptions, func(context.Context) error) error {
	return errors.New("unexpected paused launch")
}

func (b *delayedRestartLaunchBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	if !b.replacementAlive.Load() {
		return nil, nil
	}
	return []backend.RuntimeDiscovery{{Runtime: b.replacementRuntime, Alive: true}}, nil
}

func (b *delayedRestartLaunchBackend) completeLaunch() {
	b.launchPresent.Store(false)
	b.replacementAlive.Store(true)
}

type delayedRestartNetwork struct {
	mu       sync.Mutex
	released []domain.NetworkAttachment
}

func (*delayedRestartNetwork) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	return domain.NetworkAttachment{NICs: []domain.NICAttachment{{
		AttachmentID: "replacement-attachment", Slot: 0, NetworkID: "replacement-network",
		Tap: "vmtap-replacement", NamespacePID: 42,
	}}}, nil
}

func (n *delayedRestartNetwork) Release(_ context.Context, attachment domain.NetworkAttachment) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.released = append(n.released, attachment)
	return nil
}

func (*delayedRestartNetwork) Destroy(context.Context, domain.Network) error { return nil }

func (n *delayedRestartNetwork) releasedTap(tap string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, attachment := range n.released {
		for _, nic := range attachment.NICs {
			if nic.Tap == tap {
				return true
			}
		}
	}
	return false
}

func runCanceledForcedRestart(t *testing.T, runtime *delayedRestartLaunchBackend, causes ...error) (*state.Store, *delayedRestartNetwork, error) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: recoveryMachineID, Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "original-generation", Phase: domain.RuntimeRunning,
			PIDFile: "/runtime/original/qemu.pid", QMPPath: "/runtime/original/qmp.sock",
			PID: 4141, ProcessStartTime: 72, HostBootID: "host-boot",
			NICs: []domain.RuntimeNIC{{
				AttachmentID: "original-attachment", Slot: 0, NetworkID: "original-network",
				Tap: "vmtap-original", NamespacePID: 41, Phase: domain.RuntimeNICAttached,
			}},
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	network := &delayedRestartNetwork{}
	service := NewMachineService(store, nil, runtime, network)
	restartCtx, cancelRestart := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancelRestart(context.Canceled) })
	restartDone := make(chan error, 1)
	go func() {
		_, err := service.Restart(restartCtx, machine.ID, true)
		restartDone <- err
	}()
	select {
	case <-runtime.startEntered:
	case <-time.After(time.Second):
		t.Fatal("forced restart did not begin launching the replacement QEMU runtime")
	}
	cause := context.Canceled
	if len(causes) != 0 {
		cause = causes[0]
	}
	cancelRestart(cause)
	select {
	case err := <-restartDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Restart() error = %v, want context cancellation at the BMC worker boundary", err)
		}
		return store, network, err
	case <-time.After(time.Second):
		t.Fatal("forced restart did not return after its BMC worker context was canceled")
	}
	return nil, nil, nil
}

func reconcileCanceledRestart(ctx context.Context, store *state.Store, network *delayedRestartNetwork, runtime *delayedRestartLaunchBackend) error {
	service := NewMachineService(store, nil, runtime, network)
	reconciler := newMachineRecovery(store, network, runtime)
	reconciler.Restart = func(ctx context.Context, target string) error {
		_, err := service.ReconcileRestart(ctx, target)
		return err
	}
	return reconciler.Reconcile(ctx)
}

func TestForcedRestartRecoveryRetainsPendingRuntimeUntilQEMUPublishesPID(t *testing.T) {
	backend := newDelayedRestartLaunchBackend()
	store, network, restartErr := runCanceledForcedRestart(t, backend)
	if !errors.Is(restartErr, context.Canceled) {
		t.Errorf("Restart() error = %v, want context cancellation", restartErr)
	}

	pending, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.State != domain.MachineStopped || pending.Runtime == nil ||
		pending.Runtime.Generation != backend.replacementRuntime.Generation || pending.Runtime.Phase != domain.RuntimeLaunching {
		t.Errorf("machine after canceled BMC restart = %#v, want stopped with the launching replacement runtime retained", pending)
	}
	if network.releasedTap("vmtap-replacement") {
		t.Error("canceled BMC restart released replacement TAP while the matching QEMU launch was still present")
	}
	if _, err := store.Update(t.Context(), recoveryMachineID, func(current *domain.Machine) error {
		current.BootSetting = testNetworkSetting(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	backend.completeLaunch()
	if err := reconcileCanceledRestart(t.Context(), store, network, backend); err != nil {
		t.Fatalf("reconcile after delayed QEMU PID publication: %v", err)
	}
	recovered, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.State != domain.MachineRunning || recovered.Runtime == nil || recovered.BootIntent != nil ||
		!testPendingNetwork(recovered) ||
		recovered.Runtime.Generation != backend.replacementRuntime.Generation {
		t.Fatalf("machine after recovery = %#v, want running replacement runtime with later network boot retained", recovered)
	}
	if !backend.replacementAlive.Load() {
		t.Fatal("replacement QEMU runtime was stopped during restart recovery")
	}
	if network.releasedTap("vmtap-replacement") {
		t.Fatal("restart recovery released the live replacement TAP")
	}
	if got := backend.kills.Load(); got != 1 {
		t.Fatalf("QEMU kills = %d, want only the requested forced stop of the original runtime", got)
	}
	if err := reconcileCanceledRestart(t.Context(), store, network, backend); err != nil {
		t.Fatalf("repeat reconciliation after delayed QEMU cleanup: %v", err)
	}
}

func TestForcedRestartRecoveryRetainsPendingRuntimeWhenLaunchInspectionFails(t *testing.T) {
	backend := newDelayedRestartLaunchBackend()
	observationError := errors.New("inspect replacement QEMU launch")
	backend.launchObservationError = observationError
	store, network, restartErr := runCanceledForcedRestart(t, backend)
	if !errors.Is(restartErr, context.Canceled) {
		t.Errorf("Restart() error = %v, want context cancellation", restartErr)
	}
	pending, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.State != domain.MachineStopped || pending.Runtime == nil || pending.Runtime.Generation != backend.replacementRuntime.Generation {
		t.Errorf("machine after failed launch inspection = %#v, want stopped with the replacement runtime retained", pending)
	}
	if network.releasedTap("vmtap-replacement") {
		t.Error("failed launch inspection released replacement TAP before QEMU state was known")
	}
	if err := reconcileCanceledRestart(t.Context(), store, network, backend); !errors.Is(err, observationError) {
		t.Fatalf("reconcile with launch-inspection failure = %v, want %v", err, observationError)
	}

	backend.launchObservationError = nil
	backend.completeLaunch()
	if err := reconcileCanceledRestart(t.Context(), store, network, backend); err != nil {
		t.Fatalf("reconcile after launch inspection recovered: %v", err)
	}
}

func TestForcedRestartRecoveryPromotesRuntimeWhosePIDAppearsAtCancellation(t *testing.T) {
	backend := newDelayedRestartLaunchBackend()
	backend.publishPIDBeforeReturn = true
	store, network, _ := runCanceledForcedRestart(t, backend)
	stopped, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != domain.MachineStopped || stopped.Runtime == nil || stopped.BootIntent == nil {
		t.Fatalf("machine after canceled restart with published replacement PID = %#v, want durable pending replacement", stopped)
	}
	if !backend.replacementAlive.Load() {
		t.Fatal("replacement QEMU with a published PID did not survive cancellation")
	}
	if network.releasedTap("vmtap-replacement") {
		t.Fatal("canceled restart released the live replacement runtime TAP")
	}
	if got := backend.kills.Load(); got != 1 {
		t.Fatalf("QEMU kills = %d, want only the original runtime stopped", got)
	}
	if err := reconcileCanceledRestart(t.Context(), store, network, backend); err != nil {
		t.Fatalf("reconcile after replacement PID publication: %v", err)
	}
	recovered, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil || recovered.State != domain.MachineRunning || recovered.Runtime == nil || recovered.BootIntent != nil {
		t.Fatalf("machine after replacement adoption = %#v, %v", recovered, err)
	}
	if !backend.replacementAlive.Load() || backend.kills.Load() != 1 {
		t.Fatal("replacement QEMU was killed during adoption")
	}
}

func TestForcedRestartRecoveryRetriesCanceledLaunchWithNoQEMURemaining(t *testing.T) {
	backend := newDelayedRestartLaunchBackend()
	backend.noProcessAfterCancel = true
	store, network, _ := runCanceledForcedRestart(t, backend)
	stopped, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.State != domain.MachineStopped || stopped.Runtime == nil || stopped.BootIntent == nil {
		t.Fatalf("machine after canceled launch without QEMU = %#v, want durable pending restart", stopped)
	}
	if network.releasedTap("vmtap-replacement") {
		t.Fatal("prepared TAP was released before reconciliation proved the launch absent")
	}
	if got := backend.kills.Load(); got != 1 {
		t.Fatalf("QEMU kills = %d, want only the original runtime stopped", got)
	}
	if err := reconcileCanceledRestart(t.Context(), store, network, backend); err != nil {
		t.Fatalf("reconcile after canceled launch without QEMU: %v", err)
	}
	recovered, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil || recovered.State != domain.MachineRunning || recovered.Runtime == nil || recovered.BootIntent != nil {
		t.Fatalf("machine after retrying absent replacement launch = %#v, %v", recovered, err)
	}
	if !network.releasedTap("vmtap-replacement") {
		t.Fatal("reconciliation did not release the abandoned prepared TAP before retrying")
	}
	if got := backend.kills.Load(); got != 1 {
		t.Fatalf("QEMU kills after recovery = %d, want only the original runtime stopped", got)
	}
}

type publicationRecoveryFixture struct {
	startRecoveryFixture
	publication domain.PortPublication
}

func newPublicationRecoveryFixture(t *testing.T) publicationRecoveryFixture {
	t.Helper()
	fixture := newStartRecoveryFixture(t)
	if _, err := fixture.store.Update(t.Context(), recoveryMachineID, func(machine *domain.Machine) error {
		machine.AllowEgress = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	startRecoveryMachine(t, fixture)
	return publicationRecoveryFixture{
		startRecoveryFixture: fixture,
		publication: domain.PortPublication{
			ListenAddress: "127.0.0.1", HostPort: 18080, GuestPort: 80, Protocol: "tcp",
		},
	}
}

func TestMachinePublishRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[publicationRecoveryFixture]{
		New: newPublicationRecoveryFixture,
		Run: func(ctx context.Context, fixture publicationRecoveryFixture) error {
			_, err := fixture.service.Publish(ctx, recoveryMachineID, fixture.publication)
			return err
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, ErrPublicationExists) },
		Verify: func(t *testing.T, fixture publicationRecoveryFixture) {
			t.Helper()
			verifyPublicationRecovery(t, fixture, true)
		},
		WantPlan: []string{"publish QEMU port forward", "update machine state"},
	})
}

func TestMachineUnpublishRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[publicationRecoveryFixture]{
		New: func(t *testing.T) publicationRecoveryFixture {
			fixture := newPublicationRecoveryFixture(t)
			if _, err := fixture.service.Publish(t.Context(), recoveryMachineID, fixture.publication); err != nil {
				t.Fatal(err)
			}
			return fixture
		},
		Run: func(ctx context.Context, fixture publicationRecoveryFixture) error {
			_, err := fixture.service.Unpublish(ctx, fixture.publication.Endpoint())
			return err
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, ErrPublicationNotFound) },
		Verify: func(t *testing.T, fixture publicationRecoveryFixture) {
			t.Helper()
			verifyPublicationRecovery(t, fixture, false)
		},
		WantPlan: []string{"remove QEMU port forward", "update machine state"},
	})
}

func verifyPublicationRecovery(t *testing.T, fixture publicationRecoveryFixture, want bool) {
	t.Helper()
	machine, err := fixture.store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	saved := false
	for _, publication := range machine.Publications {
		saved = saved || publication == fixture.publication
	}
	runtime, exists := fixture.runtime.Machines()[recoveryMachineID]
	applied := false
	if exists {
		for _, publication := range runtime.PortForwards {
			applied = applied || publication == (toolqemu.PortForward{
				ListenAddress: fixture.publication.ListenAddress, HostPort: fixture.publication.HostPort,
				GuestPort: fixture.publication.GuestPort, Protocol: fixture.publication.Protocol,
			})
		}
	}
	if saved != want || applied != want {
		t.Fatalf("publication saved/applied = %t/%t, want %t; machine = %#v; runtime = %#v", saved, applied, want, machine, runtime)
	}
}

func TestDisconnectDuringReplacementLaunchKeepsExactCleanupLocator(t *testing.T) {
	runtime := newDelayedRestartLaunchBackend()
	store, network, err := runCanceledForcedRestart(t, runtime, invocation.ErrClientDisconnected)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Restart error = %v, want cancellation", err)
	}
	machine, err := store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || machine.Runtime == nil || machine.Runtime.Generation != runtime.replacementRuntime.Generation {
		t.Fatalf("disconnected replacement lost its accepted intent or exact locator: %#v", machine)
	}
	if err := reconcileCanceledRestart(t.Context(), store, network, runtime); !errors.Is(err, errDelayedLaunchIdentity) {
		t.Fatal(err)
	}
	if network.releasedTap("vmtap-replacement") {
		t.Fatal("ambiguous replacement launch lost its networking before process identity was available")
	}
	runtime.completeLaunch()
	if err := reconcileCanceledRestart(t.Context(), store, network, runtime); err != nil {
		t.Fatal(err)
	}
	machine, err = store.Resolve(t.Context(), recoveryMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent != nil || machine.Runtime == nil || machine.Runtime.Generation != runtime.replacementRuntime.Generation || machine.State != domain.MachineRunning || runtime.starts.Load() != 1 {
		t.Fatalf("disconnected replacement did not converge to its accepted runtime: %#v", machine)
	}
}

func TestForceKillPreemptsRestartReplacementAndKeepsMachineStopped(t *testing.T) {
	store, _, _ := newWaitingControlService(t)
	runtime := newDelayedRestartLaunchBackend()
	network := &delayedRestartNetwork{}
	service := NewMachineService(store, nil, runtime, network)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	restartDone := make(chan error, 1)
	go func() {
		_, err := service.Restart(ctx, "node", false)
		restartDone <- err
	}()
	waitControlEntered(t, runtime.startEntered)
	killDone := make(chan error, 1)
	go func() {
		_, err := service.Kill(t.Context(), "node")
		killDone <- err
	}()
	if err := waitControlResult(t, killDone); err != nil {
		t.Fatal(err)
	}
	if err := waitControlResult(t, restartDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restart error = %v, want force preemption cancellation", err)
	}
	if err := reconcileCanceledRestart(t.Context(), store, network, runtime); err != nil {
		t.Fatal(err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.State != domain.MachineStopped || machine.Runtime != nil || machine.BootIntent != nil || runtime.starts.Load() != 1 || runtime.kills.Load() != 1 {
		t.Fatalf("force-killed replacement resumed: machine=%#v starts=%d kills=%d", machine, runtime.starts.Load(), runtime.kills.Load())
	}
}

func TestDisconnectedForceRestartRetainsTakenOverIntent(t *testing.T) {
	store, _, _ := newWaitingControlService(t)
	runtime := newDelayedRestartLaunchBackend()
	network := &delayedRestartNetwork{}
	service := NewMachineService(store, nil, runtime, network)
	if _, err := service.RequestRestart(t.Context(), "node", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(context.Canceled) })
	done := make(chan error, 1)
	go func() {
		_, err := service.Restart(ctx, "node", true)
		done <- err
	}()
	waitControlEntered(t, runtime.startEntered)
	cancel(invocation.ErrClientDisconnected)
	if err := waitControlResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restart error = %v, want cancellation", err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent == nil || !machine.BootIntent.Force || machine.Runtime == nil || machine.Runtime.Generation != runtime.replacementRuntime.Generation {
		t.Fatalf("force takeover lost accepted intent or pending runtime locator: %#v", machine)
	}
}
