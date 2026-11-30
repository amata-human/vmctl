// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestObservationServiceListsCatalogAndObservedExports(t *testing.T) {
	store := state.MustNew(t.TempDir())
	createdAt := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	private := domain.Network{ID: "private-id", Name: "private", Bridge: "vmbprivate", MTU: 9000, CreatedAt: createdAt}
	if err := store.AddNetwork(t.Context(), private); err != nil {
		t.Fatal(err)
	}
	export := NewExport(private, "export-id", createdAt)
	export.DesiredState = domain.ExportVisible
	export.OperationState = domain.ExportReady
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingExportRuntime{observed: domain.ExportRuntimeAttached}
	service := NewObservationService(store, runtime)
	service.NewID = func() (string, error) { return "default-id", nil }
	service.Now = func() time.Time { return createdAt.Add(time.Hour) }

	observations, err := service.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.observes != 1 || len(observations) != 2 {
		t.Fatalf("list observations = %d, %#v", runtime.observes, observations)
	}
	byName := make(map[string]Observation, len(observations))
	for _, observation := range observations {
		byName[observation.Network.Name] = observation
	}
	if got := byName["default"]; got.Network.ID != "default-id" || got.Network.Bridge != BridgeNameForID("default-id") || got.Export != nil {
		t.Fatalf("default observation = %#v", got)
	}
	if got := byName["private"]; got.Export == nil || *got.Export != export || got.Runtime != domain.ExportRuntimeAttached {
		t.Fatalf("private observation = %#v", got)
	}
}

func TestObservationServiceInspectReturnsUnexportedNetwork(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "private-id", Name: "private", Bridge: "vmbprivate", MTU: 1500, CreatedAt: time.Now().UTC()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingExportRuntime{observed: domain.ExportRuntimePresent}
	service := NewObservationService(store, runtime)
	observation, err := service.Inspect(t.Context(), network.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(observation.Network, network) || observation.Export != nil || observation.Runtime != "" || runtime.observes != 0 {
		t.Fatalf("inspection = %#v, observe calls = %d", observation, runtime.observes)
	}
}

func TestObservationServiceReconcileReportsOnlySavedExports(t *testing.T) {
	store := state.MustNew(t.TempDir())
	createdAt := time.Now().UTC()
	for _, network := range []domain.Network{
		{ID: "one-id", Name: "one", Bridge: "vmbone", MTU: 1500, CreatedAt: createdAt},
		{ID: "two-id", Name: "two", Bridge: "vmbtwo", MTU: 1500, CreatedAt: createdAt.Add(time.Second)},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	one, err := store.ResolveNetwork(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	export := NewExport(one, "export-id", createdAt)
	export.DesiredState = domain.ExportHidden
	export.OperationState = domain.ExportReady
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	service := NewObservationService(store, &recordingExportRuntime{observed: domain.ExportRuntimeAbsent})
	observations, err := service.Reconcile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(observations) != 1 || observations[0].Network.Name != "one" || observations[0].Export == nil || observations[0].Runtime != domain.ExportRuntimeAbsent {
		t.Fatalf("reconcile observations = %#v", observations)
	}
}

func TestObservationServiceClassifiesExportObservationFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "private-id", Name: "private", Bridge: "vmbprivate", MTU: 1500, CreatedAt: time.Now().UTC()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	export := NewExport(network, "export-id", time.Now().UTC())
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("observe failed")
	service := NewObservationService(store, &recordingExportRuntime{observeErr: cause})
	_, err := service.Inspect(t.Context(), network.Name)
	const want = "network export could not be inspected\n  network: private\n  hint: inspect host network state and retry 'vm network inspect private'"
	if err == nil || err.Error() != want || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("Inspect() error = %q, want %q", err, want)
	}
}

func TestObservationServiceHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	service := NewObservationService(state.MustNew(t.TempDir()), nil)
	_, err := service.List(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("List() error = %v", err)
	}
}
