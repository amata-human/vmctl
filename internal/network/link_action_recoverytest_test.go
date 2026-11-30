// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package network

import (
	"context"
	"errors"
	"testing"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

type linkRecoveryFixture struct {
	store   *state.Store
	client  *ipdry.Client
	service LinkService
	network domain.Network
}

func newLinkRecoveryFixture(t *testing.T) linkRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	closeNetworkRecoveryStore(t, store)
	const namespacePID = 4242
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmb-provisioning", MTU: 1500, NamespacePID: namespacePID}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "consumer-id", Name: "consumer", State: domain.MachineRunning,
		Runtime: &domain.Runtime{NICs: []domain.RuntimeNIC{{NetworkID: network.ID, Tap: "retain-tap"}}},
	}); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.AddNamespace(namespacePID, network.ID)
	client.AddHostInterface(ipdry.HostInterface{Name: "admin0", Kind: "veth", MTU: 1500, Up: true})
	if err := client.EnsureBridge(t.Context(), namespacePID, toolip.Bridge{Name: network.Bridge, MTU: network.MTU}); err != nil {
		t.Fatal(err)
	}
	runtimes := NewRuntimeServicesWithClients(store, client, nil)
	exports := NewExportService(store, runtimes.Exports)
	exports.NewID = func() (string, error) { return "export-id", nil }
	exports.Now = func() time.Time { return time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC) }
	service := NewLinkService(store, runtimes.Links, exports)
	service.NewID = func() (string, error) { return "link-id", nil }
	service.Now = exports.Now
	return linkRecoveryFixture{store: store, client: client, service: service, network: network}
}

func (f linkRecoveryFixture) assertPresent(t *testing.T) {
	t.Helper()
	link, err := f.store.NetworkLink(t.Context(), f.network.ID)
	if err != nil || link.DesiredState != domain.NetworkLinkPresent || link.OperationState != domain.NetworkLinkReady {
		t.Fatalf("saved link = %#v, %v", link, err)
	}
	export, err := f.store.NetworkExport(t.Context(), f.network.ID)
	if err != nil || export.DesiredState != domain.ExportVisible || export.OperationState != domain.ExportReady {
		t.Fatalf("saved export = %#v, %v", export, err)
	}
	observed, err := f.client.ObserveHostNetworkLink(t.Context(), ipHostNetworkLink(f.network, export, link))
	if err != nil || observed.State != toolip.HostNetworkLinkReady {
		t.Fatalf("runtime link = %#v, %v", observed, err)
	}
}

func TestNetworkLinkCreateRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[linkRecoveryFixture]{
		New:            newLinkRecoveryFixture,
		AttemptTimeout: 5 * time.Second,
		Run: func(ctx context.Context, fixture linkRecoveryFixture) error {
			_, err := fixture.service.Create(ctx, fixture.network, "admin0")
			return err
		},
		Verify: func(t *testing.T, fixture linkRecoveryFixture) { fixture.assertPresent(t) },
		WantPlan: []string{
			"add network link state", "update network link state", "add network export state",
			toolip.DescribeExportCreateVeth, toolip.DescribeExportEnterNamespace,
			toolip.DescribeExportIdentifyHost, toolip.DescribeExportMovePeer,
			toolip.DescribeExportIdentifyPeer, toolip.DescribeExportAttachPeer,
			toolip.DescribeExportEnableHost, toolip.DescribeExportLeaveNamespace,
			"update network export state", toolip.DescribeOperation(toolip.OperationEnsureHostNetworkLink),
			"update network link state",
		},
	})
}

func TestNetworkLinkRemoveRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[linkRecoveryFixture]{
		AttemptTimeout: 5 * time.Second,
		New: func(t *testing.T) linkRecoveryFixture {
			fixture := newLinkRecoveryFixture(t)
			if _, err := fixture.service.Create(t.Context(), fixture.network, "admin0"); err != nil {
				t.Fatal(err)
			}
			return fixture
		},
		Run: func(ctx context.Context, fixture linkRecoveryFixture) error {
			_, err := fixture.service.Remove(ctx, fixture.network.Name)
			return err
		},
		Verify: func(t *testing.T, fixture linkRecoveryFixture) {
			if _, err := fixture.store.NetworkLink(t.Context(), fixture.network.ID); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("saved link after removal error = %v", err)
			}
			if _, err := fixture.store.NetworkExport(t.Context(), fixture.network.ID); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("saved export after removal error = %v", err)
			}
			if target := fixture.client.HostInterfaces()["admin0"]; target.Master != "" {
				t.Fatalf("external interface after removal = %#v", target)
			}
		},
		AcceptRecoveryError: func(err error) bool { return errors.Is(err, identifier.ErrNotFound) },
		WantPlan: []string{
			"update network link state", toolip.DescribeOperation(toolip.OperationRemoveHostNetworkLink),
			"update network export state", toolip.DescribeOperation(toolip.OperationHideExport),
			"update network export state", "remove network export state", "remove network link state",
		},
	})
}
