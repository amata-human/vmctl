// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/network"
)

func TestNetworkCreateForwardsIntentWithDeadline(t *testing.T) {
	service := NewNetworkService(NetworkServiceConfig{
		CreateResolved: func(ctx context.Context, request network.CreationRequest) (domain.Network, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("create context has no deadline")
			}
			return domain.Network{ID: "network-id", Name: request.Name, MTU: request.MTU, Options: request.Options}, nil
		},
	})
	response, err := service.Create(t.Context(), CreateNetworkRequest{Name: "data", MTU: 9000, Options: domain.NetworkOptions{ForwardLLDP: true}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Network.ID != "network-id" || response.Network.Name != "data" || response.Network.MTU != 9000 || !response.Network.Options.ForwardLLDP {
		t.Fatalf("response = %#v", response)
	}
}

func TestNetworkListReturnsTypedObservations(t *testing.T) {
	export := domain.NetworkExport{ID: "export-id", DesiredState: domain.ExportVisible}
	service := NewNetworkService(NetworkServiceConfig{
		ListObserved: func(context.Context) ([]network.Observation, error) {
			return []network.Observation{{Network: domain.Network{ID: "network-id", Name: "data"}, Export: &export, Runtime: domain.ExportRuntimeAttached}}, nil
		},
	})
	response, err := service.List(t.Context(), ListNetworksRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Observations) != 1 || response.Observations[0].Network.Name != "data" || response.Observations[0].Export.ID != "export-id" || response.Observations[0].Runtime != domain.ExportRuntimeAttached {
		t.Fatalf("response = %#v", response)
	}
}

func TestNetworkExportPreservesResolvedNetworkOnFailure(t *testing.T) {
	exportErr := errors.New("simulated export failure")
	service := NewNetworkService(NetworkServiceConfig{
		Resolve: func(context.Context, string) (domain.Network, error) {
			return domain.Network{ID: "network-id", Name: "data"}, nil
		},
		ExportResolved: func(ctx context.Context, _ domain.Network) (network.ExportResult, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("export context has no deadline")
			}
			return network.ExportResult{}, exportErr
		},
	})
	response, err := service.Export(t.Context(), NetworkTargetRequest{Target: "network-id"})
	if !errors.Is(err, exportErr) {
		t.Fatalf("Export() error = %v, want %v", err, exportErr)
	}
	if response.Network.Name != "data" {
		t.Fatalf("response = %#v", response)
	}
}

func TestNetworkReconcileRoutesMachineScopeWithDeadline(t *testing.T) {
	service := NewNetworkService(NetworkServiceConfig{
		ReconcileMachine: func(ctx context.Context, target string) (domain.Machine, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("machine reconciliation context has no deadline")
			}
			return domain.Machine{ID: "machine-id", Name: target}, nil
		},
		ReconcileObserved: func(context.Context) ([]network.Observation, error) {
			t.Fatal("network-wide reconciliation was called for machine scope")
			return nil, nil
		},
	})
	response, err := service.Reconcile(t.Context(), ReconcileNetworksRequest{Machine: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine == nil || response.Machine.Name != "node" || len(response.Observations) != 0 {
		t.Fatalf("response = %#v", response)
	}
}
