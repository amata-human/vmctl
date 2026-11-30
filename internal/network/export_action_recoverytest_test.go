// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package network

import (
	"context"
	"testing"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

type exportRecoveryFixture struct {
	store   *state.Store
	client  *ipdry.Client
	service ExportService
	network domain.Network
}

func newExportRecoveryFixture(t *testing.T) exportRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	closeNetworkRecoveryStore(t, store)
	const namespacePID = 4242
	network := domain.Network{
		ID: "network-id", Name: "provisioning", Bridge: "vmb-provisioning",
		MTU: 1500, NamespacePID: namespacePID,
	}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.AddNamespace(namespacePID, network.ID)
	if err := client.EnsureBridge(t.Context(), namespacePID, toolip.Bridge{Name: network.Bridge, MTU: network.MTU}); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntimeServicesWithClients(store, client, nil).Exports
	service := NewExportService(store, runtime)
	service.NewID = func() (string, error) { return "export-id", nil }
	service.Now = func() time.Time { return time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC) }
	return exportRecoveryFixture{store: store, client: client, service: service, network: network}
}

func (f exportRecoveryFixture) assertConverged(t *testing.T) {
	t.Helper()
	saved, err := f.store.NetworkExport(t.Context(), f.network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID != "export-id" || saved.DesiredState != domain.ExportVisible || saved.OperationState != domain.ExportReady {
		t.Fatalf("saved export = %#v", saved)
	}
	observed, err := f.client.ObserveExport(t.Context(), f.network.NamespacePID, ipExport(f.network, saved))
	if err != nil || observed.State != toolip.ExportPresent {
		t.Fatalf("runtime export = %#v, %v", observed, err)
	}
}

func TestExportServiceRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[exportRecoveryFixture]{
		New: newExportRecoveryFixture,
		Run: func(ctx context.Context, fixture exportRecoveryFixture) error {
			_, err := fixture.service.Export(ctx, fixture.network)
			return err
		},
		Verify: func(t *testing.T, fixture exportRecoveryFixture) { fixture.assertConverged(t) },
		WantPlan: []string{
			"add network export state",
			toolip.DescribeExportCreateVeth,
			toolip.DescribeExportEnterNamespace,
			toolip.DescribeExportIdentifyHost,
			toolip.DescribeExportMovePeer,
			toolip.DescribeExportIdentifyPeer,
			toolip.DescribeExportAttachPeer,
			toolip.DescribeExportEnableHost,
			toolip.DescribeExportLeaveNamespace,
			"update network export state",
		},
	})
}
