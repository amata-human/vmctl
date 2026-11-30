// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type fakeBackend struct {
	commands      []string
	startErr      error
	attachErr     error
	observeErr    error
	cleanupErr    error
	observations  []backend.NetworkAttachmentObservation
	publishErr    error
	unpublishErr  error
	startOptions  []backend.StartOptions
	startMachines []domain.Machine
}

func (b *fakeBackend) ObserveNetworkAttachment(_ context.Context, _ domain.Machine, nic domain.RuntimeNIC) (backend.NetworkAttachmentObservation, error) {
	b.commands = append(b.commands, "observe-network")
	if b.observeErr != nil {
		return backend.NetworkAttachmentObservation{}, b.observeErr
	}
	if len(b.observations) != 0 {
		observation := b.observations[0]
		b.observations = b.observations[1:]
		return observation, nil
	}
	return backend.NetworkAttachmentObservation{DevicePresent: true, NetdevID: nic.NetdevID}, nil
}

func (b *fakeBackend) RemoveNetworkAttachmentBackend(_ context.Context, _ domain.Machine, _ domain.RuntimeNIC) error {
	b.commands = append(b.commands, "cleanup-network-backend")
	return b.cleanupErr
}

type catalogNetwork struct{ store *state.Store }

func (n catalogNetwork) Prepare(ctx context.Context, _ domain.Machine) (domain.NetworkAttachment, error) {
	_, err := n.store.EnsureDefaultNetwork(ctx, domain.Network{ID: "network", Name: "default"})
	return domain.NetworkAttachment{}, err
}
func (n catalogNetwork) Release(ctx context.Context, _ domain.NetworkAttachment) error {
	_, err := n.store.List(ctx)
	return err
}
func (catalogNetwork) Destroy(context.Context, domain.Network) error { return nil }

func (b *fakeBackend) Start(_ context.Context, machine domain.Machine, _ domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	b.commands = append(b.commands, "start")
	b.startOptions = append(b.startOptions, options)
	b.startMachines = append(b.startMachines, machine)
	return &domain.Runtime{QMPPath: "/qmp", Accelerator: options.Accelerator}, b.startErr
}

func TestStartStateAppliedRequiresMatchingRuntimeGeneration(t *testing.T) {
	change := transitionChange{target: transitionTarget{ResultState: domain.MachineRunning}}
	started := &domain.Runtime{Generation: "new-generation", BootID: "guest-boot", QMPPath: "/runtime/qmp.sock"}
	machine := domain.Machine{
		State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "old-generation",
			BootID:     started.BootID,
			QMPPath:    started.QMPPath,
		},
	}
	if startStateApplied(machine, change, started) {
		t.Fatal("start from a different runtime generation was treated as committed")
	}
	machine.Runtime.Generation = started.Generation
	if !startStateApplied(machine, change, started) {
		t.Fatal("matching runtime generation was not treated as committed")
	}
}

func TestStartConsumesPendingBMCNetworkBootOnlyAfterSuccessfulLaunch(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		startErr    error
		wantPending bool
	}{
		{name: "successful launch"},
		{name: "failed launch", startErr: errors.New("launch failed"), wantPending: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			machine := domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped, BootOnceNetwork: true, BootSetting: testNetworkSetting(true)}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			runtime := &fakeBackend{startErr: testCase.startErr}
			_, err := (MachineService{transitions: transitionService{Store: store, Backend: runtime}}).Start(t.Context(), machine.ID)
			if (err != nil) != (testCase.startErr != nil) {
				t.Fatalf("Start() error = %v", err)
			}
			if len(runtime.startMachines) != 1 || !testPendingNetwork(runtime.startMachines[0]) {
				t.Fatalf("backend start machine = %#v, want armed network boot", runtime.startMachines)
			}
			saved, resolveErr := store.Resolve(t.Context(), machine.ID)
			if resolveErr != nil {
				t.Fatal(resolveErr)
			}
			if testPendingNetwork(saved) != testCase.wantPending {
				t.Fatalf("saved pending boot = %t, want %t", testPendingNetwork(saved), testCase.wantPending)
			}
			if !saved.BootOnceNetwork {
				t.Fatal("consuming the runtime request changed immutable image intent")
			}
			if testCase.startErr != nil {
				runtime.startErr = nil
				if _, err := (MachineService{transitions: transitionService{Store: store, Backend: runtime}}).Start(t.Context(), machine.ID); err != nil {
					t.Fatal(err)
				}
				if len(runtime.startMachines) != 2 || !testPendingNetwork(runtime.startMachines[1]) {
					t.Fatal("retry lost the failed launch's network boot request")
				}
			}
		})
	}
}

func TestColdStartsDoNotRearmImageNetworkBoot(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineStopped,
		BootOnceNetwork: true, BootSetting: testNetworkSetting(true),
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := NewMachineService(store, nil, runtime, nil)
	for boot := range 3 {
		started, err := service.Start(t.Context(), machine.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantNetwork := boot == 0
		if testPendingNetwork(runtime.startMachines[boot]) != wantNetwork {
			t.Fatalf("cold start %d: network boot = %t, want %t", boot, testPendingNetwork(runtime.startMachines[boot]), wantNetwork)
		}
		if !started.BootOnceNetwork || testPendingNetwork(started) {
			t.Fatalf("cold start %d changed image intent or retained a consumed request", boot)
		}
		if _, err := service.Stop(t.Context(), machine.ID); err != nil {
			t.Fatal(err)
		}
	}
}
func (b *fakeBackend) Stop(context.Context, domain.Machine) error {
	b.commands = append(b.commands, "stop")
	return nil
}
func (b *fakeBackend) Kill(context.Context, domain.Machine) error {
	b.commands = append(b.commands, "kill")
	return nil
}
func (b *fakeBackend) Freeze(context.Context, domain.Machine) error {
	b.commands = append(b.commands, "freeze")
	return nil
}
func (b *fakeBackend) Unfreeze(context.Context, domain.Machine) error {
	b.commands = append(b.commands, "unfreeze")
	return nil
}
func (b *fakeBackend) AttachNetwork(_ context.Context, _ domain.Machine, nic domain.MachineNIC, attachment domain.NICAttachment) (domain.RuntimeNIC, error) {
	b.commands = append(b.commands, "attach-network")
	if b.attachErr != nil {
		return domain.RuntimeNIC{}, b.attachErr
	}
	return domain.RuntimeNIC{
		AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID,
		Tap: attachment.Tap, NamespacePID: attachment.NamespacePID,
		DeviceID: fmt.Sprintf("nic-device-%d", nic.Slot), NetdevID: fmt.Sprintf("nic-netdev-%d", nic.Slot), Phase: domain.RuntimeNICAttached,
	}, nil
}
func (b *fakeBackend) Publish(context.Context, domain.Machine, domain.PortPublication) error {
	b.commands = append(b.commands, "publish")
	return b.publishErr
}
func (b *fakeBackend) Unpublish(context.Context, domain.Machine, domain.PortPublication) error {
	b.commands = append(b.commands, "unpublish")
	return b.unpublishErr
}

func TestLifecycleTransitions(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "bb000000-0000-4000-8000-000000000000", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{}
	startedAt := time.Date(2026, time.September, 2, 18, 30, 0, 0, time.UTC)
	service := MachineService{transitions: transitionService{Store: store, Backend: backend, Now: func() time.Time { return startedAt }}}
	ctx := t.Context()

	running, err := service.Start(ctx, "b")
	if err != nil || running.State != domain.MachineRunning || running.Runtime == nil || !running.Runtime.StartedAt.Equal(startedAt) {
		t.Fatalf("Start = %#v, %v", running, err)
	}
	frozen, err := service.Freeze(ctx, "node")
	if err != nil || frozen.State != domain.MachineFrozen {
		t.Fatalf("Freeze = %#v, %v", frozen, err)
	}
	resumed, err := service.Unfreeze(ctx, "node")
	if err != nil || resumed.State != domain.MachineRunning {
		t.Fatalf("Unfreeze = %#v, %v", resumed, err)
	}
	stopped, err := service.Stop(ctx, "node")
	if err != nil || stopped.State != domain.MachineStopped || stopped.Runtime != nil {
		t.Fatalf("Stop = %#v, %v", stopped, err)
	}
	if want := "start,freeze,unfreeze,stop"; join(backend.commands) != want {
		t.Fatalf("commands = %q, want %q", join(backend.commands), want)
	}
}

func TestMachineRestartUsesGracefulOrForcedShutdownPolicy(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		force bool
		want  string
	}{{name: "graceful", want: "stop,start"}, {name: "forced", force: true, want: "kill,start"}} {
		t.Run(testCase.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, QMPPath: "/qmp", Accelerator: acceleration.TCG}}); err != nil {
				t.Fatal(err)
			}
			backend := &fakeBackend{}
			service := MachineService{transitions: transitionService{Store: store, Backend: backend}}
			machine, err := service.Restart(t.Context(), "node", testCase.force)
			if err != nil || machine.State != domain.MachineRunning {
				t.Fatalf("Restart = %#v, %v", machine, err)
			}
			if got := join(backend.commands); got != testCase.want {
				t.Fatalf("commands = %q, want %q", got, testCase.want)
			}
			if len(backend.startOptions) != 1 || backend.startOptions[0].Accelerator != acceleration.TCG {
				t.Fatalf("restart start options = %#v, want persisted TCG policy", backend.startOptions)
			}
			if machine.Runtime == nil || machine.Runtime.Accelerator != acceleration.TCG {
				t.Fatalf("restarted runtime = %#v, want persisted TCG policy", machine.Runtime)
			}
		})
	}
}

func TestMachineRestartRequestReturnsAfterDurableIntentWithoutRuntimeEffects(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning, BootSetting: testNetworkSetting(true),
		Runtime: &domain.Runtime{
			Generation: "original", Phase: domain.RuntimeRunning,
			QMPPath: "/qmp", Accelerator: acceleration.TCG,
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := MachineService{store: store, transitions: transitionService{Store: store, Backend: runtime}}

	accepted, err := service.RequestRestart(t.Context(), machine.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if accepted.State != domain.MachineRunning || accepted.Runtime == nil ||
		accepted.Runtime.Generation != machine.Runtime.Generation || accepted.BootIntent == nil ||
		!accepted.BootIntent.Force || accepted.BootIntent.Accelerator != acceleration.TCG ||
		accepted.BootIntent.Option.Source != domain.BootNetwork || !testPendingNetwork(accepted) {
		t.Fatalf("accepted restart = %#v", accepted)
	}
	if len(runtime.commands) != 0 {
		t.Fatalf("restart request performed runtime effects: %q", join(runtime.commands))
	}
	persisted, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.BootIntent == nil || !persisted.BootIntent.Force ||
		persisted.BootIntent.Accelerator != acceleration.TCG ||
		persisted.BootIntent.Option.Source != domain.BootNetwork || !testPendingNetwork(persisted) {
		t.Fatalf("persisted restart request = %#v", persisted.BootIntent)
	}
}

func TestMachineRestartUsesReservedBootWithoutConsumingLaterRequest(t *testing.T) {
	for _, testCase := range []struct {
		name               string
		reservedNetwork    bool
		laterNetwork       bool
		wantLaunchNetwork  bool
		wantPendingNetwork bool
	}{
		{
			name:            "restored disk does not cancel reserved network boot",
			reservedNetwork: true, wantLaunchNetwork: true,
		},
		{
			name:         "later network request is retained for the following boot",
			laterNetwork: true, wantPendingNetwork: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			machine := domain.Machine{
				ID: "machine-id", Name: "node", State: domain.MachineRunning,
				BootOnceNetwork: true,
				BootSetting:     testNetworkSetting(testCase.reservedNetwork),
				Runtime: &domain.Runtime{
					Generation: "original", Phase: domain.RuntimeRunning,
					QMPPath: "/qmp", Accelerator: acceleration.TCG,
				},
			}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			runtime := &fakeBackend{}
			service := MachineService{store: store, transitions: transitionService{Store: store, Backend: runtime}}
			if _, err := service.RequestRestart(t.Context(), machine.ID, true); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
				current.BootSetting = testNetworkSetting(testCase.laterNetwork)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			restarted, err := service.ReconcileRestart(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(runtime.startMachines) != 1 ||
				(runtime.startMachines[0].BootIntent.Option.Source == domain.BootNetwork) != testCase.wantLaunchNetwork {
				t.Fatalf("replacement launch = %#v, want network boot %t", runtime.startMachines, testCase.wantLaunchNetwork)
			}
			if restarted.BootIntent != nil || testPendingNetwork(restarted) != testCase.wantPendingNetwork {
				t.Fatalf("restarted machine = %#v, want pending network boot %t", restarted, testCase.wantPendingNetwork)
			}
		})
	}
}

type manualDeadlineContext struct{ context.Context }

func (c manualDeadlineContext) Err() error {
	if c.Context.Err() == nil {
		return nil
	}
	return context.DeadlineExceeded
}

func newManualDeadlineContext(parent context.Context) (manualDeadlineContext, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	return manualDeadlineContext{Context: ctx}, cancel
}

type deadlineStopBackend struct {
	*fakeBackend
	expire func()
}

func (b deadlineStopBackend) Stop(ctx context.Context, _ domain.Machine) error {
	b.commands = append(b.commands, "stop")
	b.expire()
	<-ctx.Done()
	return nil
}

func TestStopFinalizesStateWithFreshContextAfterDeadline(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{QMPPath: "/qmp", NICs: []domain.RuntimeNIC{{Tap: "vmttest"}}},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	stopCtx, expireStop := newManualDeadlineContext(t.Context())
	defer expireStop()
	runtime := deadlineStopBackend{fakeBackend: &fakeBackend{}, expire: expireStop}
	service := MachineService{transitions: transitionService{
		Store: store, Backend: runtime, Network: catalogNetwork{store: store},
	}}
	stopped, err := service.Stop(stopCtx, machine.ID)
	want := "machine stopped after the operation timed out\n" +
		"  machine: node\n" +
		"  saved state: stopped\n" +
		"  hint: run 'vm start node' if the machine should be running"
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop() error = %v, want context deadline exceeded", err)
	}
	if err.Error() != want {
		t.Fatalf("Stop() error = %q, want %q", err, want)
	}
	if !IsAppliedTransitionContextError(err) {
		t.Fatal("Stop() error does not identify the durably applied transition")
	}
	if IsAppliedTransitionContextError(diagnostic.WithRelated(err, errors.New("claim release failed"))) {
		t.Fatal("applied transition with a related cleanup failure was treated as safe to continue")
	}
	if stopped.State != domain.MachineStopped || stopped.Runtime != nil {
		t.Fatalf("Stop() machine = %#v, want stopped without runtime", stopped)
	}
	saved, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if saved.State != domain.MachineStopped || saved.Runtime != nil {
		t.Fatalf("saved machine = %#v, want stopped without runtime", saved)
	}
}

func TestStopFrozenResumesBeforePowerdown(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "id", Name: "node", State: domain.MachineFrozen, Runtime: &domain.Runtime{QMPPath: "/qmp"}}); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{}
	_, err := (MachineService{transitions: transitionService{Store: store, Backend: backend}}).Stop(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if want := "unfreeze,stop"; join(backend.commands) != want {
		t.Fatalf("commands = %q, want %q", join(backend.commands), want)
	}
}

func TestLifecycleStateErrorIsStructured(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	_, err := (MachineService{transitions: transitionService{Store: store, Backend: &fakeBackend{}}}).Freeze(t.Context(), "node")
	want := "machine cannot be frozen\n" +
		"  machine: node\n" +
		"  current state: stopped\n" +
		"  required state: running\n" +
		"  hint: run 'vm start node' first"
	if err == nil || err.Error() != want {
		t.Fatalf("Freeze error = %q, want %q", err, want)
	}
	if !errors.Is(err, ErrInvalidState) {
		t.Fatal("structured lifecycle error does not retain ErrInvalidState")
	}
}

func TestKillFrozenImmediatelyStopsMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "id", Name: "node", State: domain.MachineFrozen, Runtime: &domain.Runtime{QMPPath: "/qmp"}}); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{}
	machine, err := (MachineService{transitions: transitionService{Store: store, Backend: backend}}).Kill(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.State != domain.MachineStopped || machine.Runtime != nil {
		t.Fatalf("Kill = %#v, want stopped machine without runtime", machine)
	}
	if want := "kill"; join(backend.commands) != want {
		t.Fatalf("commands = %q, want %q", join(backend.commands), want)
	}
}

func TestStartAllowsNetworkManagerToUpdateCatalog(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	service := MachineService{transitions: transitionService{Store: store, Backend: &fakeBackend{}, Network: catalogNetwork{store: store}}}
	done := make(chan error, 1)
	go func() {
		_, err := service.Start(t.Context(), "node")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start deadlocked while the network manager updated the catalog")
	}
}

func TestStopAllowsNetworkManagerToReadCatalog(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{
		ID: "id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{QMPPath: "/qmp", NICs: []domain.RuntimeNIC{{Tap: "vmttest"}}},
	}); err != nil {
		t.Fatal(err)
	}
	service := MachineService{transitions: transitionService{Store: store, Backend: &fakeBackend{}, Network: catalogNetwork{store: store}}}
	done := make(chan error, 1)
	go func() {
		_, err := service.Stop(t.Context(), "node")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop deadlocked while the network manager read the catalog")
	}
}

func join(values []string) string {
	result := ""
	for index, value := range values {
		if index > 0 {
			result += ","
		}
		result += value
	}
	return result
}

// This backend has no external processes outside its saved runtime snapshots.
func (b *fakeBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	return nil, nil
}
