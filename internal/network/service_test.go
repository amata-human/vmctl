// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

const testNetworkID = "aa000000-0000-4000-8000-000000000000"

func TestNetworkServiceCreatesNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	createdAt := time.Date(2026, time.August, 18, 12, 0, 0, 0, time.FixedZone("test", -7*60*60))
	service := NewNetworkService(store, nil)
	service.NewID = func() (string, error) { return testNetworkID, nil }
	service.Now = func() time.Time { return createdAt }

	created, err := service.Create(t.Context(), CreationRequest{Name: "private", MTU: 1500})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != testNetworkID || created.Bridge != BridgeNameForID(testNetworkID) || !created.CreatedAt.Equal(createdAt.UTC()) {
		t.Fatalf("created network = %#v", created)
	}
	stored, err := store.ResolveNetwork(t.Context(), testNetworkID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, created) {
		t.Fatalf("stored network = %#v, want %#v", stored, created)
	}
}

func TestNetworkServiceRejectsInvalidCreationMTU(t *testing.T) {
	service := NewNetworkService(state.MustNew(t.TempDir()), nil)
	_, err := service.Create(t.Context(), CreationRequest{Name: "private", MTU: 100})
	if err == nil {
		t.Fatal("Create() unexpectedly succeeded")
	}
	const want = "network MTU is invalid\n  received MTU: 100\n  expected range: 576–65535"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestNetworkServiceRejectsEmptyCreationName(t *testing.T) {
	service := NewNetworkService(state.MustNew(t.TempDir()), nil)
	_, err := service.Create(t.Context(), CreationRequest{MTU: 1500})
	if err == nil {
		t.Fatal("Create() unexpectedly succeeded")
	}
	const want = "network name is required\n  expected value: a non-empty network name"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestNetworkServiceRejectsDirectDestructionOfStackNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := testNetwork()
	network.Stack = "examples/demo/vm.yaml"
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	service := NewNetworkService(store, nil)

	_, err := service.Destroy(t.Context(), DestructionRequest{Target: network.ID})
	if err == nil {
		t.Fatal("Destroy() unexpectedly succeeded")
	}
	const want = "network is managed by a stack\n  network: private\n  stack: examples/demo/vm.yaml\n  hint: use 'vm stack rm \"examples/demo/vm.yaml\"' to destroy the owning stack"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: network.ID, AllowStackManaged: true}); err != nil {
		t.Fatalf("Destroy(AllowStackManaged) error = %v", err)
	}
}

func TestNetworkServiceRemovesStateBeforeRuntimeCleanup(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := testNetwork()
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingNetworkDestroyer{destroy: func(_ context.Context, got domain.Network) error {
		if got.ID != network.ID {
			t.Fatalf("runtime network = %#v, want %#v", got, network)
		}
		if _, err := store.ResolveNetwork(t.Context(), network.ID); !errors.Is(err, identifier.ErrNotFound) {
			t.Fatalf("network remained registered during runtime cleanup: %v", err)
		}
		return nil
	}}
	service := NewNetworkService(store, runtime)
	if _, err := service.Destroy(t.Context(), DestructionRequest{Target: network.Name}); err != nil {
		t.Fatal(err)
	}
	if runtime.calls != 1 {
		t.Fatalf("runtime calls = %d, want 1", runtime.calls)
	}
}

func TestNetworkServiceRestoresStateAfterRuntimeCleanupFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := testNetwork()
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	runtimeErr := errors.New("remove namespace")
	service := NewNetworkService(store, &recordingNetworkDestroyer{destroy: func(context.Context, domain.Network) error { return runtimeErr }})

	_, err := service.Destroy(t.Context(), DestructionRequest{Target: network.ID})
	var cleanup *RuntimeCleanupError
	if !errors.As(err, &cleanup) || !errors.Is(err, runtimeErr) {
		t.Fatalf("Destroy() error = %T %v", err, err)
	}
	if cleanup.Network.ID != network.ID {
		t.Fatalf("cleanup network = %#v", cleanup.Network)
	}
	const want = "network runtime cleanup failed\n  network: private\n  recovery: the network record was restored\n  hint: inspect the network runtime before retrying"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if restored, resolveErr := store.ResolveNetwork(t.Context(), network.ID); resolveErr != nil || !reflect.DeepEqual(restored, network) {
		t.Fatalf("restored network = %#v, %v", restored, resolveErr)
	}
}

func TestNetworkServiceReportsRuntimeAndRollbackFailure(t *testing.T) {
	base := state.MustNew(t.TempDir())
	network := testNetwork()
	if err := base.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	runtimeErr := errors.New("remove namespace")
	rollbackErr := errors.New("restore network")
	store := &failingNetworkRestoreStore{LifecycleStore: base, err: rollbackErr}
	service := NewNetworkService(store, &recordingNetworkDestroyer{destroy: func(context.Context, domain.Network) error { return runtimeErr }})

	_, err := service.Destroy(t.Context(), DestructionRequest{Target: network.ID})
	if !errors.Is(err, runtimeErr) || !errors.Is(err, rollbackErr) || !errors.Is(err, ErrRuntimeStateDisagreement) {
		t.Fatalf("Destroy() error = %v", err)
	}
	const want = "network runtime cleanup failed and its saved state could not be restored\n  network: private\n  possible saved state: deleted\n  possible runtime state: present\n  hint: inspect the state database and network namespace before retrying"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestNetworkServiceRejectsNetworkChangeInsideRemovalTransaction(t *testing.T) {
	base := state.MustNew(t.TempDir())
	network := testNetwork()
	if err := base.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	store := &racingNetworkStore{Store: base}
	runtime := &recordingNetworkDestroyer{}
	service := NewNetworkService(store, runtime)
	_, err := service.Destroy(t.Context(), DestructionRequest{Target: network.ID})
	if !errors.Is(err, ErrNetworkChanged) || !strings.Contains(err.Error(), "changed during the operation") {
		t.Fatalf("Destroy() error = %v", err)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
	if current, resolveErr := base.ResolveNetwork(t.Context(), network.ID); resolveErr != nil || current.NamespacePID != 42 {
		t.Fatalf("changed network = %#v, %v", current, resolveErr)
	}
}

type recordingNetworkDestroyer struct {
	destroy func(context.Context, domain.Network) error
	calls   int
}

func (d *recordingNetworkDestroyer) Destroy(ctx context.Context, network domain.Network) error {
	d.calls++
	if d.destroy != nil {
		return d.destroy(ctx, network)
	}
	return nil
}

type failingNetworkRestoreStore struct {
	LifecycleStore
	err error
}

func (s *failingNetworkRestoreStore) AddNetwork(context.Context, domain.Network) error { return s.err }

type racingNetworkStore struct {
	*state.Store
}

func (s *racingNetworkStore) RemoveNetworkIf(ctx context.Context, target string, check func(domain.Network) error) (domain.Network, error) {
	network, err := s.ResolveNetwork(ctx, target)
	if err != nil {
		return domain.Network{}, err
	}
	swapped, err := s.CompareAndSwapNetworkNamespacePID(ctx, network.ID, network.NamespacePID, 42)
	if err != nil {
		return domain.Network{}, err
	}
	if !swapped {
		return domain.Network{}, errors.New("network namespace race was not injected")
	}
	return s.Store.RemoveNetworkIf(ctx, target, check)
}

func testNetwork() domain.Network {
	return domain.Network{
		ID: testNetworkID, Name: "private", Bridge: BridgeNameForID(testNetworkID), MTU: 1500,
		CreatedAt: time.Date(2026, time.August, 18, 19, 0, 0, 0, time.UTC),
	}
}
