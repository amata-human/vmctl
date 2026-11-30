// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestMachineServiceExposesMachineSpecificTransitions(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, &fakeBackend{}, nil)

	frozen, err := service.Freeze(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if frozen.State != domain.MachineFrozen {
		t.Fatalf("state = %q, want %q", frozen.State, domain.MachineFrozen)
	}
}

type signalingClaimStore struct {
	*state.Store
	claimAttempted chan struct{}
	claimSignal    sync.Once
}

func (s *signalingClaimStore) ClaimMachineOperation(ctx context.Context, machineID string) (func() error, error) {
	s.claimSignal.Do(func() { close(s.claimAttempted) })
	return s.Store.ClaimMachineOperation(ctx, machineID)
}

type concurrentStartBackend struct {
	fakeBackend
	mu           sync.Mutex
	startCalls   int
	stopCalls    int
	startEntered chan struct{}
	releaseStart chan struct{}
}

type pendingRuntimeBackend struct {
	fakeBackend
	startEntered chan struct{}
	releaseStart chan struct{}
}

func (b *pendingRuntimeBackend) PrepareStart(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions) (*domain.Runtime, error) {
	return &domain.Runtime{
		Generation: "runtime-generation",
		Phase:      domain.RuntimePrepared,
		PIDFile:    "/runtime/pending/qemu.pid",
		QMPPath:    "/runtime/pending/qmp.sock",
		LogPath:    "/runtime/pending/qemu.log",
		BootID:     "guest-boot",
	}, nil
}

func (b *pendingRuntimeBackend) Start(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions) (*domain.Runtime, error) {
	close(b.startEntered)
	<-b.releaseStart
	return &domain.Runtime{
		Generation:       "runtime-generation",
		Phase:            domain.RuntimeRunning,
		PIDFile:          "/runtime/pending/qemu.pid",
		PID:              4242,
		ProcessStartTime: 73,
		HostBootID:       "host-boot",
		QMPPath:          "/runtime/pending/qmp.sock",
		LogPath:          "/runtime/pending/qemu.log",
		BootID:           "guest-boot",
	}, nil
}

func TestStartPersistsPendingRuntimeBeforeLaunch(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "pending-machine", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &pendingRuntimeBackend{startEntered: make(chan struct{}), releaseStart: make(chan struct{})}
	service := NewMachineService(store, nil, runtime, nil)

	type result struct {
		machine domain.Machine
		err     error
	}
	completed := make(chan result, 1)
	go func() {
		started, err := service.Start(t.Context(), machine.ID)
		completed <- result{machine: started, err: err}
	}()
	select {
	case <-runtime.startEntered:
	case <-time.After(time.Second):
		t.Fatal("machine start did not reach the runtime")
	}
	pending, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.State != domain.MachineStopped || pending.Runtime == nil || pending.Runtime.PIDFile != "/runtime/pending/qemu.pid" || pending.Runtime.PID != 0 {
		t.Fatalf("pending machine = %#v, want stopped machine with incomplete durable runtime locator", pending)
	}
	close(runtime.releaseStart)
	select {
	case result := <-completed:
		if result.err != nil || result.machine.State != domain.MachineRunning || result.machine.Runtime == nil || result.machine.Runtime.PID != 4242 {
			t.Fatalf("Start() = %#v, %v", result.machine, result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("machine start did not complete")
	}
}

func TestReconcileSkipsActiveStartWithoutChangingPendingRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{ID: "pending-machine", Name: "node", State: domain.MachineStopped}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &pendingRuntimeBackend{startEntered: make(chan struct{}), releaseStart: make(chan struct{})}
	service := NewMachineService(store, nil, runtime, nil)
	startDone := make(chan error, 1)
	go func() {
		_, err := service.Start(t.Context(), machine.ID)
		startDone <- err
	}()
	select {
	case <-runtime.startEntered:
	case <-time.After(time.Second):
		t.Fatal("machine start did not reach the runtime")
	}

	if err := service.RecoverAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending.State != domain.MachineStopped || pending.Runtime == nil || pending.Runtime.Phase != domain.RuntimeLaunching {
		t.Fatalf("machine during active start = %#v, want unchanged launching runtime", pending)
	}
	close(runtime.releaseStart)
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("machine start did not complete")
	}
	stored, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != domain.MachineRunning || stored.Runtime == nil || stored.Runtime.PID != 4242 {
		t.Fatalf("stored machine = %#v, want promoted running runtime", stored)
	}
}

func (b *concurrentStartBackend) Start(_ context.Context, _ domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions) (*domain.Runtime, error) {
	b.mu.Lock()
	b.startCalls++
	call := b.startCalls
	if call == 1 {
		close(b.startEntered)
	}
	b.mu.Unlock()
	<-b.releaseStart
	return &domain.Runtime{BootID: fmt.Sprintf("boot-%d", call), QMPPath: "/runtime/qmp.sock"}, nil
}

func (b *concurrentStartBackend) Stop(context.Context, domain.Machine) error {
	b.mu.Lock()
	b.stopCalls++
	b.mu.Unlock()
	return nil
}

func (b *concurrentStartBackend) calls() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.startCalls, b.stopCalls
}

func TestConcurrentStartsSerializeAcrossMachineServices(t *testing.T) {
	directory := t.TempDir()
	firstStore := state.MustNew(directory)
	secondStore := &signalingClaimStore{Store: state.MustNew(directory), claimAttempted: make(chan struct{})}
	t.Cleanup(func() {
		if err := errors.Join(secondStore.Close(), firstStore.Close()); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{ID: "aa000000-0000-4000-8000-000000000000", Name: "node", State: domain.MachineStopped}
	if err := firstStore.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	runtime := &concurrentStartBackend{startEntered: make(chan struct{}), releaseStart: make(chan struct{})}
	var releaseStart sync.Once
	releaseRuntime := func() { releaseStart.Do(func() { close(runtime.releaseStart) }) }
	defer releaseRuntime()
	firstService := NewMachineService(firstStore, nil, runtime, nil)
	secondService := NewMachineService(secondStore, nil, runtime, nil)

	type result struct {
		machine domain.Machine
		err     error
	}
	firstResult := make(chan result, 1)
	secondResult := make(chan result, 1)
	go func() {
		started, err := firstService.Start(t.Context(), machine.ID)
		firstResult <- result{machine: started, err: err}
	}()
	select {
	case <-runtime.startEntered:
	case <-time.After(time.Second):
		t.Fatal("first start did not reach the runtime")
	}
	go func() {
		started, err := secondService.Start(t.Context(), machine.ID)
		secondResult <- result{machine: started, err: err}
	}()
	select {
	case <-secondStore.claimAttempted:
	case <-time.After(time.Second):
		t.Fatal("second start did not attempt the shared machine claim")
	}
	releaseRuntime()

	var first, second result
	select {
	case first = <-firstResult:
	case <-time.After(time.Second):
		t.Fatal("first start did not complete")
	}
	select {
	case second = <-secondResult:
	case <-time.After(time.Second):
		t.Fatal("second start did not complete")
	}
	if first.err != nil || first.machine.State != domain.MachineRunning {
		t.Fatalf("first start = %#v, %v", first.machine, first.err)
	}
	if !errors.Is(second.err, ErrInvalidState) {
		t.Fatalf("second start error = %v, want invalid-state conflict", second.err)
	}
	startCalls, stopCalls := runtime.calls()
	if startCalls != 1 || stopCalls != 0 {
		t.Fatalf("runtime calls = start %d, stop %d; want start 1, stop 0", startCalls, stopCalls)
	}
	stored, err := firstStore.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != domain.MachineRunning || stored.Runtime == nil || stored.Runtime.BootID != "boot-1" {
		t.Fatalf("stored machine = %#v, want running boot-1 runtime", stored)
	}
}
