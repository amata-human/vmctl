// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package network

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

const recoveryNetworkID = "cc000000-0000-4000-8000-000000000020"

var recoveryNetworkCreatedAt = time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)

type networkRecoveryRuntime struct{ present bool }

func (r *networkRecoveryRuntime) Destroy(ctx context.Context, _ domain.Network) error {
	return action.Do(ctx, "remove network runtime", func() error {
		r.present = false
		return nil
	})
}

type networkRecoveryFixture struct {
	store   *state.Store
	runtime *networkRecoveryRuntime
	service NetworkService
	request CreationRequest
}

func newNetworkRecoveryFixture(t *testing.T, present bool) networkRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	closeNetworkRecoveryStore(t, store)
	if _, err := store.ListNetworks(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime := &networkRecoveryRuntime{present: present}
	request := CreationRequest{
		ID: recoveryNetworkID, Name: "fabric", Bridge: "vmbr-recovery", MTU: 1500,
		CreatedAt: recoveryNetworkCreatedAt,
	}
	return networkRecoveryFixture{
		store: store, runtime: runtime, service: NewNetworkService(store, runtime), request: request,
	}
}

func closeNetworkRecoveryStore(t *testing.T, store *state.Store) {
	t.Helper()
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close network recovery state: %v", err)
		}
	})
}

func TestNetworkCreateRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[networkRecoveryFixture]{
		New: func(t *testing.T) networkRecoveryFixture {
			return newNetworkRecoveryFixture(t, false)
		},
		Run: func(ctx context.Context, fixture networkRecoveryFixture) error {
			_, err := fixture.service.Create(ctx, fixture.request)
			return err
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, state.ErrNetworkExists) },
		Verify: func(t *testing.T, fixture networkRecoveryFixture) {
			t.Helper()
			network, err := fixture.store.ResolveNetwork(t.Context(), recoveryNetworkID)
			if err != nil {
				t.Fatal(err)
			}
			if network.Name != fixture.request.Name || network.Bridge != fixture.request.Bridge || network.MTU != fixture.request.MTU {
				t.Fatalf("network = %#v", network)
			}
		},
		WantPlan: []string{"add network state"},
	})
}

func TestNetworkDestroyContinuesAfterCatalogRemovalAcknowledgementIsLost(t *testing.T) {
	fixture := newNetworkRecoveryFixture(t, true)
	if _, err := fixture.service.Create(t.Context(), fixture.request); err != nil {
		t.Fatal(err)
	}
	controller := recoverymatrix.NewInjector(recoverymatrix.Injection{
		Occurrence: 1,
		Phase:      recoverymatrix.After,
	})
	removed, err := fixture.service.Destroy(
		action.WithController(t.Context(), controller),
		DestructionRequest{Target: recoveryNetworkID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if removed.ID != recoveryNetworkID {
		t.Fatalf("removed network = %#v", removed)
	}
	if _, err := fixture.store.ResolveNetwork(t.Context(), recoveryNetworkID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("network remains: %v", err)
	}
	if fixture.runtime.present {
		t.Fatal("network runtime remains")
	}
	wantPlan := []string{"remove network state", "remove network runtime"}
	if got := controller.Plan(); len(got) != len(wantPlan) || got[0] != wantPlan[0] || got[1] != wantPlan[1] {
		t.Fatalf("action plan = %#v, want %#v", got, wantPlan)
	}
}
