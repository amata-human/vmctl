// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"testing"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestNetworkOptionsReachNamespaceAndHostBridges(t *testing.T) {
	for _, forward := range []bool{false, true} {
		name := "disabled"
		var want uint16
		if forward {
			name, want = "enabled", 16384
		}
		t.Run(name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			services, client := dryServices(store)
			creator := NewNetworkService(store, nil)
			network, err := creator.Create(t.Context(), CreationRequest{Name: "fabric", MTU: 1500, Options: domain.NetworkOptions{ForwardLLDP: forward}})
			if err != nil {
				t.Fatal(err)
			}
			client.AddHostInterface(ipdry.HostInterface{Name: "uplink0", MTU: 1500, Up: true})
			links := NewLinkService(store, services.Links, NewExportService(store, services.Exports))
			result, err := links.Create(t.Context(), network, "uplink0")
			if err != nil {
				t.Fatal(err)
			}
			saved, err := store.ResolveNetwork(t.Context(), network.ID)
			if err != nil {
				t.Fatal(err)
			}
			bridge := client.Namespaces()[saved.NamespacePID].Bridges[network.Bridge]
			if bridge.GroupForwardMask != want {
				t.Fatalf("namespace bridge = %#v, want mask %d", bridge, want)
			}
			hostLink := toolip.HostNetworkLink{
				Bridge: result.Link.Bridge, Alias: networkLinkAlias(result.Link.ID),
				ExternalInterface: "uplink0", ExportInterface: result.Export.HostInterface,
				ExportAlias: exportAlias(result.Export.ID), MTU: 1500, GroupForwardMask: want,
			}
			observed, err := client.ObserveHostNetworkLink(t.Context(), hostLink)
			if err != nil || observed.State != toolip.HostNetworkLinkReady {
				t.Fatalf("host link = %#v, %v", observed, err)
			}
			// Simulate runtime loss and repair through normal link reconciliation.
			if err := client.StopNamespace(t.Context(), saved.NamespacePID); err != nil {
				t.Fatal(err)
			}
			if _, err := links.Create(t.Context(), saved, "uplink0"); err != nil {
				t.Fatal(err)
			}
			saved, err = store.ResolveNetwork(t.Context(), network.ID)
			if err != nil {
				t.Fatal(err)
			}
			bridge = client.Namespaces()[saved.NamespacePID].Bridges[network.Bridge]
			if bridge.Name != network.Bridge || bridge.GroupForwardMask != want {
				t.Fatalf("repaired namespace bridge = %#v", bridge)
			}
			hostLink.GroupForwardMask ^= 16384
			if err := client.EnsureHostNetworkLink(t.Context(), hostLink); err != nil {
				t.Fatal(err)
			}
			if _, err := links.Create(t.Context(), saved, "uplink0"); err != nil {
				t.Fatal(err)
			}
			hostLink.GroupForwardMask = want
			observed, err = client.ObserveHostNetworkLink(t.Context(), hostLink)
			if err != nil || observed.State != toolip.HostNetworkLinkReady {
				t.Fatalf("repaired host link = %#v, %v", observed, err)
			}
		})
	}
}

func TestPrepareUsesSavedLLDPOption(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "fabric", Bridge: "vmbfabric", MTU: 1500, CreatedAt: time.Now(), Options: domain.NetworkOptions{ForwardLLDP: true}}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	services, client := dryServices(store)
	attachment, err := services.Attachments.Prepare(t.Context(), domain.Machine{
		ID: "abcdef00-0000-4000-8000-000000000000", NICs: []domain.MachineNIC{{NetworkID: network.ID, NetworkName: network.Name}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTapFiles(t, attachment)
	bridge := client.Namespaces()[attachment.NICs[0].NamespacePID].Bridges[network.Bridge]
	if bridge.GroupForwardMask != 16384 {
		t.Fatalf("guest bridge = %#v", bridge)
	}
}
