// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type recordingNetwork struct{ released []domain.NetworkAttachment }

type identityObserver struct {
	identity      domain.ProcessIdentity
	alive         bool
	err           error
	launchPresent bool
	launchErr     error
}

type discoveryObserver struct {
	identityObserver
	discovered []backend.RuntimeDiscovery
	err        error
}

func (o discoveryObserver) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	return append([]backend.RuntimeDiscovery(nil), o.discovered...), o.err
}

type runtimeReplacementClient struct {
	toolqemu.Client
	entered             chan struct{}
	replacementFinished chan struct{}
	identity            domain.ProcessIdentity
}

func (c *runtimeReplacementClient) ObserveProcess(ctx context.Context, _ toolqemu.Target) (toolqemu.ProcessObservation, error) {
	close(c.entered)
	select {
	case <-c.replacementFinished:
		return toolqemu.ProcessObservation{
			Alive: true, PID: c.identity.PID, StartTime: c.identity.StartTime, HostBootID: c.identity.HostBootID,
		}, nil
	case <-ctx.Done():
		return toolqemu.ProcessObservation{}, ctx.Err()
	}
}

func (o identityObserver) Alive(context.Context, domain.Machine) (bool, error) {
	return o.alive, o.err
}

func (o identityObserver) RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error) {
	return o.identity, o.alive, o.err
}

func (o identityObserver) RuntimeLaunchPresent(context.Context, domain.Machine) (bool, error) {
	return o.launchPresent, o.launchErr
}

func (n *recordingNetwork) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	return domain.NetworkAttachment{}, nil
}

func TestReconcileReturnsRuntimeObservationFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("process inspection failed")
	reconciler := machineRecovery{Store: store, Network: &recordingNetwork{}, Alive: func(domain.Machine) (bool, error) {
		return false, cause
	}}
	if err := reconciler.Reconcile(t.Context()); !errors.Is(err, cause) {
		t.Fatalf("Reconcile() error = %v, want %v", err, cause)
	}
	current, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != domain.MachineRunning || current.Runtime == nil {
		t.Fatalf("machine changed after inspection failure: %#v", current)
	}
}

func TestReconcileAdoptsUniqueLiveDiscoveredRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	discovered := backend.RuntimeDiscovery{Alive: true, LaunchPresent: true, Runtime: domain.Runtime{
		Generation: "runtime-generation", Phase: domain.RuntimeOrphaned,
		PIDFile: "/runtime/machine/runtime-generation/qemu.pid", PID: 4242,
		ProcessStartTime: 73, HostBootID: "host-boot", QMPPath: "/runtime/machine/runtime-generation/qmp.sock",
	}}
	observer := discoveryObserver{
		identityObserver: identityObserver{alive: true, identity: domain.ProcessIdentity{
			PID: discovered.Runtime.PID, StartTime: discovered.Runtime.ProcessStartTime, HostBootID: discovered.Runtime.HostBootID,
		}},
		discovered: []backend.RuntimeDiscovery{discovered},
	}
	if err := newMachineRecovery(store, nil, observer).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil || current.State != domain.MachineRunning || current.Runtime == nil ||
		current.Runtime.Generation != discovered.Runtime.Generation || current.Runtime.Phase != domain.RuntimeRunning ||
		current.Runtime.PID != discovered.Runtime.PID || current.Runtime.BootID == "" {
		t.Fatalf("machine after orphan discovery = %#v, %v", current, resolveErr)
	}
}

func TestReconcileRefusesDiscoveredRuntimeWithIncompleteIdentity(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	discovered := backend.RuntimeDiscovery{Alive: true, Runtime: domain.Runtime{
		Generation: "runtime-generation", Phase: domain.RuntimeOrphaned,
		PIDFile: "/runtime/machine/runtime-generation/qemu.pid",
		QMPPath: "/runtime/machine/runtime-generation/qmp.sock",
		PID:     4242,
	}}
	err := newMachineRecovery(store, nil, discoveryObserver{discovered: []backend.RuntimeDiscovery{discovered}}).Reconcile(t.Context())
	want := "discovered machine runtime cannot be adopted safely\n" +
		"  machine: node\n" +
		"  runtime generation: runtime-generation\n" +
		"  hint: inspect the discovered runtime identity and locator before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("Reconcile() error = %q, want %q", err, want)
	}
	current, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil || current.State != domain.MachineStopped || current.Runtime != nil {
		t.Fatalf("machine after unsafe adoption refusal = %#v, %v", current, resolveErr)
	}
}

func TestReconcileDoesNotChooseBetweenMultipleDiscoveredRuntimes(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	discovered := []backend.RuntimeDiscovery{
		{Alive: true, Runtime: domain.Runtime{Generation: "first", PIDFile: "/runtime/first/qemu.pid", PID: 41}},
		{Alive: true, Runtime: domain.Runtime{Generation: "second", PIDFile: "/runtime/second/qemu.pid", PID: 42}},
	}
	err := newMachineRecovery(store, nil, discoveryObserver{discovered: discovered}).Reconcile(t.Context())
	want := "machine has an orphaned runtime\n" +
		"  machine: node\n" +
		"  saved state: stopped\n" +
		"  discovered runtimes: 2\n" +
		"  hint: inspect the machine runtime directory before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("Reconcile() error = %q, want %q", err, want)
	}
	current, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil || current.State != domain.MachineStopped || current.Runtime != nil {
		t.Fatalf("machine after ambiguous adoption refusal = %#v, %v", current, resolveErr)
	}
}

func TestReconcileConfirmsStoppedMachineWhenDiscoveryFindsNothing(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := newMachineRecovery(store, nil, discoveryObserver{}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}
func (n *recordingNetwork) Release(_ context.Context, attachment domain.NetworkAttachment) error {
	n.released = append(n.released, attachment)
	return nil
}
func (n *recordingNetwork) Destroy(context.Context, domain.Network) error { return nil }

func TestReconcileStopsStaleMachinesAndCleansRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "alive", Name: "alive", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/alive.pid", NICs: []domain.RuntimeNIC{{Tap: "vmtalive"}}}},
		{ID: "dead", Name: "dead", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/dead.pid", NICs: []domain.RuntimeNIC{{Tap: "vmtdead"}}}},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	network := &recordingNetwork{}
	reconciler := machineRecovery{
		Store: store, Network: network,
		Alive: func(machine domain.Machine) (bool, error) { return machine.ID == "alive", nil },
	}
	if err := reconciler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(network.released) != 1 || len(network.released[0].NICs) != 1 || network.released[0].NICs[0].Tap != "vmtdead" {
		t.Fatalf("released = %#v", network.released)
	}
	dead, err := store.Resolve(t.Context(), "dead")
	if err != nil || dead.State != domain.MachineStopped || dead.Runtime != nil {
		t.Fatalf("dead = %#v, %v", dead, err)
	}
	alive, err := store.Resolve(t.Context(), "alive")
	if err != nil || alive.State != domain.MachineRunning || alive.Runtime == nil {
		t.Fatalf("alive = %#v, %v", alive, err)
	}
}

func TestReconcileMachineDoesNotInspectUnrelatedMachines(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "target", Name: "target", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "target-runtime", Phase: domain.RuntimeRunning, PIDFile: "/target.pid", NICs: []domain.RuntimeNIC{{Tap: "vmttarget"}}}},
		{ID: "unrelated", Name: "unrelated", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: "other-runtime", Phase: domain.RuntimeRunning, PIDFile: "/other.pid", NICs: []domain.RuntimeNIC{{Tap: "vmtother"}}}},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	network := &recordingNetwork{}
	observed := []string{}
	reconciler := machineRecovery{
		Store: store, Network: network,
		Alive: func(machine domain.Machine) (bool, error) {
			observed = append(observed, machine.ID)
			return false, nil
		},
	}
	if err := reconciler.ReconcileMachine(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(observed, []string{"target"}) {
		t.Fatalf("observed machines = %#v", observed)
	}
	target, err := store.MachineByID(t.Context(), "target")
	if err != nil || target.State != domain.MachineStopped || target.Runtime != nil {
		t.Fatalf("target after reconciliation = %#v, %v", target, err)
	}
	unrelated, err := store.MachineByID(t.Context(), "unrelated")
	if err != nil || unrelated.State != domain.MachineRunning || unrelated.Runtime == nil {
		t.Fatalf("unrelated machine after reconciliation = %#v, %v", unrelated, err)
	}
	if len(network.released) != 1 || network.released[0].NICs[0].Tap != "vmttarget" {
		t.Fatalf("released networks = %#v", network.released)
	}
}

func TestReconcileBackfillsIdentityForLiveLegacyRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	identity := domain.ProcessIdentity{PID: 4242, StartTime: 91, HostBootID: "host-boot"}
	reconciler := newMachineRecovery(store, &recordingNetwork{}, identityObserver{identity: identity, alive: true})
	if err := reconciler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, err := store.Resolve(t.Context(), machine.ID)
	if err != nil || current.Runtime == nil || current.Runtime.PID != identity.PID || current.Runtime.ProcessStartTime != identity.StartTime || current.Runtime.HostBootID != identity.HostBootID {
		t.Fatalf("reconciled runtime = %#v, %v", current.Runtime, err)
	}
}

func TestReconcilePreventsRuntimeGenerationReplacementDuringObservation(t *testing.T) {
	directory := t.TempDir()
	firstStore := state.MustNew(directory)
	secondStore := state.MustNew(directory)
	t.Cleanup(func() {
		if err := errors.Join(secondStore.Close(), firstStore.Close()); err != nil {
			t.Error(err)
		}
	})

	firstIdentity := domain.ProcessIdentity{PID: 41, StartTime: 51, HostBootID: "first-host-boot"}
	secondIdentity := domain.ProcessIdentity{PID: 42, StartTime: 52, HostBootID: "second-host-boot"}
	machine := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000001", Name: "node",
		State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock",
			PID: firstIdentity.PID, ProcessStartTime: firstIdentity.StartTime, HostBootID: firstIdentity.HostBootID,
		},
	}
	if err := firstStore.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	client := &runtimeReplacementClient{
		entered: make(chan struct{}), replacementFinished: make(chan struct{}), identity: firstIdentity,
	}
	reconcileResult := make(chan error, 1)
	go func() {
		reconciler := newMachineRecovery(firstStore, nil, qemubackend.NewWithClient(client))
		reconcileResult <- reconciler.Reconcile(t.Context())
	}()
	select {
	case <-client.entered:
	case <-time.After(time.Second):
		t.Fatal("reconciliation did not begin runtime observation")
	}

	claimResult := make(chan error, 1)
	go func() {
		claimCtx, cancelClaim := context.WithTimeout(t.Context(), 75*time.Millisecond)
		releaseClaim, claimErr := secondStore.ClaimMachineOperation(claimCtx, machine.ID)
		cancelClaim()
		if claimErr != nil {
			close(client.replacementFinished)
			claimResult <- claimErr
			return
		}
		_, updateErr := secondStore.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
			current.Runtime.PID = secondIdentity.PID
			current.Runtime.ProcessStartTime = secondIdentity.StartTime
			current.Runtime.HostBootID = secondIdentity.HostBootID
			return nil
		})
		client.identity = secondIdentity
		releaseErr := releaseClaim()
		close(client.replacementFinished)
		claimResult <- errors.Join(updateErr, releaseErr)
	}()

	claimErr := <-claimResult
	if err := <-reconcileResult; err != nil {
		t.Fatalf("Reconcile() error = %v; an unclaimed pass would compare the first saved identity with the replacement runtime", err)
	}
	if !errors.Is(claimErr, context.DeadlineExceeded) {
		t.Fatalf("runtime replacement claim error = %v, want reconciliation to hold the machine claim", claimErr)
	}
}

func TestReconcileSkipsLockedMachineAndContinuesCatalog(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	locked := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000001", Name: "locked", State: domain.MachineRunning,
		Runtime: &domain.Runtime{Generation: "locked-runtime", Phase: domain.RuntimeRunning, PIDFile: "/runtime/locked/qemu.pid"},
	}
	stale := domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000002", Name: "stale", State: domain.MachineRunning,
		Runtime: &domain.Runtime{Generation: "stale-runtime", Phase: domain.RuntimeRunning, PIDFile: "/runtime/stale/qemu.pid"},
	}
	for _, machine := range []domain.Machine{locked, stale} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	release, err := store.ClaimMachineOperation(t.Context(), locked.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if err := (&machineRecovery{Store: store, Alive: func(domain.Machine) (bool, error) { return false, nil }}).Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	lockedAfter, err := store.MachineByID(t.Context(), locked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if lockedAfter.State != domain.MachineRunning || lockedAfter.Runtime == nil {
		t.Fatalf("locked machine after reconciliation = %#v, want unchanged running runtime", lockedAfter)
	}
	staleAfter, err := store.MachineByID(t.Context(), stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if staleAfter.State != domain.MachineStopped || staleAfter.Runtime != nil {
		t.Fatalf("unlocked stale machine after reconciliation = %#v, want stopped without runtime", staleAfter)
	}
}

func TestReconcileRejectsIncompleteLiveProcessIdentity(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	reconciler := newMachineRecovery(store, &recordingNetwork{}, identityObserver{
		identity: domain.ProcessIdentity{PID: 4242}, alive: true,
	})
	err := reconciler.Reconcile(t.Context())
	if err == nil || !strings.Contains(err.Error(), "process identity is incomplete") {
		t.Fatalf("Reconcile() error = %v, want incomplete identity failure", err)
	}
	current, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil || current.Runtime == nil || current.Runtime.PID != 0 {
		t.Fatalf("machine changed after incomplete identity: %#v, %v", current, resolveErr)
	}
}

func TestReconcileReportsUnavailablePendingRuntimeCleaner(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	identity := domain.ProcessIdentity{PID: 4242, StartTime: 91, HostBootID: "host-boot"}
	err := newMachineRecovery(store, &recordingNetwork{}, identityObserver{identity: identity, alive: true}).Reconcile(t.Context())
	want := "pending machine runtime cannot be cleaned during reconciliation\n" +
		"  machine: node\n" +
		"  hint: retry with the QEMU runtime cleanup provider available"
	if err == nil || err.Error() != want {
		t.Fatalf("Reconcile() error = %q, want %q", err, want)
	}
	current, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil || current.State != domain.MachineStopped || current.Runtime == nil || current.Runtime.PID != identity.PID {
		t.Fatalf("pending machine after unavailable cleanup = %#v, %v", current, resolveErr)
	}
}

func TestReconcilePreservesUnresolvedPendingRuntimeWhileLaunchIsPresent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	network := &recordingNetwork{}
	if err := newMachineRecovery(store, network, identityObserver{launchPresent: true}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != domain.MachineStopped || current.Runtime == nil || len(network.released) != 0 {
		t.Fatalf("unresolved pending machine/network = %#v/%#v, want retained runtime and networking", current, network.released)
	}
}

func TestReconcilePreservesUnresolvedPendingRuntimeAfterLaunchInspectionFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("process inventory unavailable")
	network := &recordingNetwork{}
	err := newMachineRecovery(store, network, identityObserver{launchErr: cause}).Reconcile(t.Context())
	want := "pending machine runtime launch could not be inspected during reconciliation\n" +
		"  machine: node\n" +
		"  system error: process inventory unavailable"
	if err == nil || err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("Reconcile() error = %q, want %q", err, want)
	}
	current, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil || current.Runtime == nil || len(network.released) != 0 {
		t.Fatalf("unresolved pending machine/network after inspection failure = %#v/%#v, %v", current, network.released, resolveErr)
	}
}

type observedRecoveryBackend struct {
	backend.VM
	observed []string
}

func (b *observedRecoveryBackend) Alive(_ context.Context, machine domain.Machine) (bool, error) {
	b.observed = append(b.observed, machine.ID)
	return false, nil
}

func TestMachineServiceRecoveryOwnsClaimsAndExactRuntimeCleanup(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, id := range []string{"busy", "target"} {
		if err := store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineRunning,
			Runtime: &domain.Runtime{Generation: id, Phase: domain.RuntimeRunning, PIDFile: "/runtime/" + id + "/qemu.pid",
				NICs: []domain.RuntimeNIC{{AttachmentID: id + "-nic", Slot: 2, NetworkID: "network", Tap: id + "-tap"}}}}); err != nil {
			t.Fatal(err)
		}
	}
	release, err := store.ClaimMachineOperation(t.Context(), "busy")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()
	provider := &observedRecoveryBackend{}
	network := &recordingNetwork{}
	var machines Recovery = NewMachineService(store, nil, provider, network)
	if err := machines.Recover(t.Context(), "busy"); err != nil {
		t.Fatal(err)
	}
	if err := machines.Recover(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(provider.observed, []string{"target"}) || len(network.released) != 1 {
		t.Fatalf("observed = %v, released = %#v", provider.observed, network.released)
	}
	nic := network.released[0].NICs[0]
	if nic.AttachmentID != "target-nic" || nic.Slot != 2 {
		t.Fatalf("cleanup lost the exact NIC identity: %#v", nic)
	}
	target, err := store.Resolve(t.Context(), "target")
	if err != nil || target.State != domain.MachineStopped || target.Runtime != nil {
		t.Fatalf("target after recovery = %#v, %v", target, err)
	}
	busy, err := store.Resolve(t.Context(), "busy")
	if err != nil || busy.State != domain.MachineRunning || busy.Runtime == nil {
		t.Fatalf("busy machine changed = %#v, %v", busy, err)
	}
}

func (o discoveryObserver) ObserveBoot(_ context.Context, m domain.Machine) (backend.BootObservation, error) {
	return backend.BootObservation{State: backend.BootExecuting, Identity: domain.ProcessIdentity{PID: m.Runtime.PID, StartTime: m.Runtime.ProcessStartTime, HostBootID: m.Runtime.HostBootID}}, o.err
}
func (o discoveryObserver) ResumeBoot(context.Context, domain.Machine, backend.StartOptions, func(context.Context) error) error {
	return errors.New("unexpected resume of discovered runtime")
}

type recoveryObserverFunc func(context.Context, domain.Machine) (bool, error)

func (f recoveryObserverFunc) Alive(ctx context.Context, machine domain.Machine) (bool, error) {
	return f(ctx, machine)
}

func TestReconcileContinuesAcrossFailedMachinesAndPhases(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "missing", Name: "a-missing", State: domain.MachineRunning},
		{ID: "broken-pending", Name: "b-pending", State: domain.MachineStopped, Runtime: &domain.Runtime{PIDFile: "/pending-broken"}},
		{ID: "pending", Name: "c-pending", State: domain.MachineStopped, Runtime: &domain.Runtime{PIDFile: "/pending"}},
		{ID: "broken-running", Name: "d-running", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/running-broken"}},
		{ID: "running", Name: "e-running", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/running"}},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	cause := errors.New("runtime observation unavailable")
	recovery := machineRecovery{Store: store, Observer: recoveryObserverFunc(func(_ context.Context, machine domain.Machine) (bool, error) {
		if strings.HasPrefix(machine.ID, "broken-") {
			return false, cause
		}
		return false, nil
	})}
	err := recovery.Reconcile(t.Context())
	if !errors.Is(err, cause) {
		t.Fatalf("missing recoverable observation failure: %v", err)
	}
	for _, id := range []string{"pending", "running"} {
		current, err := store.MachineByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if current.State != domain.MachineStopped || current.Runtime != nil {
			t.Fatalf("%s did not advance: %#v", id, current)
		}
	}
	for _, id := range []string{"broken-pending", "broken-running"} {
		current, err := store.MachineByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if current.Runtime == nil {
			t.Fatalf("%s runtime cleared despite failed observation", id)
		}
	}
}

func TestForcePreemptsOnlyTargetRecoveryClaim(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine-a", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	recovery := newMachineRecovery(store, nil)
	entered := make(chan context.Context, 1)
	finished := make(chan error, 1)
	go func() {
		finished <- recovery.withMachineOperationClaim(ctx, machine.ID, func(work context.Context) error {
			entered <- work
			<-work.Done()
			return work.Err()
		})
	}()
	var work context.Context
	select {
	case work = <-entered:
	case err := <-finished:
		t.Fatalf("recovery exited early: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, otherDone, err := store.MachineControlContext(ctx, "machine-b", true)
	if err != nil {
		t.Fatal(err)
	}
	defer otherDone()
	if work.Err() != nil {
		t.Fatal("unrelated force interrupted recovery")
	}
	_, done, err := store.MachineControlContext(ctx, machine.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	saved, err := store.MachineByID(ctx, machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.LastReconciledAt != nil {
		t.Fatal("interrupted recovery stamped completion")
	}
}
