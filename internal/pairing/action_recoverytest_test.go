// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package pairing

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestOfferRemovesKeyWhenPublicationAcknowledgementIsLost(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	const pairID = "bb000000-0000-4000-8000-000000000002"
	service := PairingService{
		Store: store,
		Keys:  &countingKeys{},
		NewID: func() (string, error) { return pairID, nil },
	}
	controller := recoverymatrix.NewInjector(recoverymatrix.Injection{
		Occurrence: 1,
		Phase:      recoverymatrix.After,
	})
	_, _, err := service.Offer(action.WithController(t.Context(), controller), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if !errors.Is(err, recoverymatrix.ErrInjected) {
		t.Fatalf("Offer() error = %v; events = %#v", err, controller.Events())
	}
	keyPath := filepath.Join(store.Dir(), "pairs", pairID, "private.key")
	if _, statErr := os.Stat(keyPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("private key remains at %s: %v", keyPath, statErr)
	}
	if pairs, listErr := store.ListNetworkPairs(t.Context()); listErr != nil || len(pairs) != 0 {
		t.Fatalf("network pairs = %#v, %v", pairs, listErr)
	}

	retried, _, retryErr := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if retryErr != nil || retried.ID != pairID {
		t.Fatalf("retry Offer() = %#v, %v", retried, retryErr)
	}
}

const recoveryPairID = "bb000000-0000-4000-8000-000000000022"

type pairRecoveryRuntime struct {
	store      *state.Store
	configured bool
}

func (r *pairRecoveryRuntime) Reconcile(ctx context.Context, pair domain.NetworkPair) error {
	pair.ApplyState = domain.PairApplying
	if err := r.store.UpdateNetworkPair(ctx, pair); err != nil {
		return err
	}
	if err := action.Do(ctx, "configure WireGuard runtime", func() error {
		r.configured = true
		return nil
	}); err != nil {
		return err
	}
	pair.ApplyState = domain.PairApplied
	return r.store.UpdateNetworkPair(ctx, pair)
}

func (r *pairRecoveryRuntime) Remove(ctx context.Context, _ domain.NetworkPair) error {
	return action.Do(ctx, "remove WireGuard runtime", func() error {
		r.configured = false
		return nil
	})
}

func (r *pairRecoveryRuntime) ObservePair(context.Context, domain.NetworkPair) (domain.PairObservation, error) {
	state := domain.PairRuntimeAbsent
	if r.configured {
		state = domain.PairRuntimeReady
	}
	return domain.PairObservation{Runtime: state}, nil
}

type pairRecoveryFixture struct {
	store   *state.Store
	runtime *pairRecoveryRuntime
	service PairingService
	pair    domain.NetworkPair
}

func newPairRecoveryFixture(t *testing.T) pairRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric", 1300)
	keyDirectory := filepath.Join(store.Dir(), "pairs", recoveryPairID)
	if err := os.MkdirAll(keyDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(keyDirectory, "private.key")
	if err := os.WriteFile(keyPath, []byte("private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	pair := domain.NetworkPair{
		ID: recoveryPairID, ProtocolVersion: 2, LocalNetworkID: network.ID,
		RemoteNetworkID: "remote-network", RemoteNetworkName: "remote-fabric",
		Role: domain.PairOfferer, PrivateKeyPath: keyPath, PublicKey: "local-public", RemotePublicKey: "remote-public",
		LocalAddress: "fd6d::10/127", RemoteAddress: "fd6d::11/127", ListenPort: 51820,
		WireGuardMTU: 1370, InterfaceName: "vmpbb000000", ExchangeState: domain.PairConfigured,
		ApplyState: domain.PairNotApplied, CreatedAt: now, UpdatedAt: now,
		Segments: []domain.PairSegment{{PairID: recoveryPairID, NetworkID: network.ID, NetworkName: network.Name,
			SegmentID: recoveryPairID, VNI: 7700, Port: 4789, MTU: network.MTU}},
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	runtime := &pairRecoveryRuntime{store: store}
	return pairRecoveryFixture{store: store, runtime: runtime, service: NewService(store, runtime), pair: pair}
}

func TestPairReconcileRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[pairRecoveryFixture]{
		New: newPairRecoveryFixture,
		Run: func(ctx context.Context, fixture pairRecoveryFixture) error {
			_, err := fixture.service.Reconcile(ctx, recoveryPairID)
			return err
		},
		Verify: func(t *testing.T, fixture pairRecoveryFixture) {
			t.Helper()
			pair, err := fixture.store.NetworkPair(t.Context(), recoveryPairID)
			if err != nil {
				t.Fatal(err)
			}
			if pair.ApplyState != domain.PairApplied || !fixture.runtime.configured {
				t.Fatalf("pair = %#v; runtime configured = %t", pair, fixture.runtime.configured)
			}
		},
		WantPlan: []string{"update network pair state", "configure WireGuard runtime", "update network pair state"},
	})
}

func TestPairRemoveRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[pairRecoveryFixture]{
		New: func(t *testing.T) pairRecoveryFixture {
			fixture := newPairRecoveryFixture(t)
			fixture.runtime.configured = true
			return fixture
		},
		Run: func(ctx context.Context, fixture pairRecoveryFixture) error {
			return fixture.service.Remove(ctx, fixture.pair)
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, identifier.ErrNotFound) },
		Verify: func(t *testing.T, fixture pairRecoveryFixture) {
			t.Helper()
			if _, err := fixture.store.NetworkPair(t.Context(), recoveryPairID); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("network pair remains: %v", err)
			}
			if _, err := os.Stat(fixture.pair.PrivateKeyPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("network pair private key remains: %v", err)
			}
			if fixture.runtime.configured {
				t.Fatal("WireGuard runtime remains configured")
			}
		},
		WantPlan: []string{"remove WireGuard runtime", "remove network pair private key", "remove network pair state"},
	})
}
