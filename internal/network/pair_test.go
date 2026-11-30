// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	toolwireguard "github.com/NVIDIA/vmctl/internal/clients/wireguard"
	wgdry "github.com/NVIDIA/vmctl/internal/clients/wireguard/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func dryPairRuntime(store *state.Store, client *ipdry.Client) (*PairRuntime, *wgdry.Client) {
	wireguard := wgdry.New()
	services := NewRuntimeServicesWithClients(store, client, wireguard)
	services.Pairs.EffectiveUID = func() int { return 0 }
	return services.Pairs, wireguard
}

func TestPairReconcileCreatesHostBornWireGuardInManagedNamespace(t *testing.T) {
	store := state.MustNew(t.TempDir())
	now := time.Now().UTC()
	network := domain.Network{ID: "cc000000-0000-4000-8000-000000000001", Name: "fabric", Bridge: "vmbcc000000", MTU: 1300, Stack: "site-a", CreatedAt: now}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "private.key")
	privateMaterial := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	if err := os.WriteFile(keyPath, []byte(privateMaterial+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000002", ProtocolVersion: 2, LocalNetworkID: network.ID,
		Role: domain.PairOfferer, PrivateKeyPath: keyPath, PublicKey: "local-public",
		RemotePublicKey: "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=",
		LocalAddress:    "fd6d::/127", RemoteAddress: "fd6d::1/127", ListenPort: 51820,
		RemoteEndpoint: "203.0.113.20:51820", PersistentKeepalive: 25, WireGuardMTU: 1380,
		InterfaceName: "vmpbb000000", ExchangeState: domain.PairConfigured, ApplyState: domain.PairApplied,
		OfferDigest: "digest", CreatedAt: now, UpdatedAt: now,
		Segments: []domain.PairSegment{{PairID: "bb000000-0000-4000-8000-000000000002", NetworkID: network.ID, NetworkName: "fabric", SegmentID: "9a8f5d98-7f87-4a75-9f67-dbe3113e2687", VNI: 7700, Port: 4789, MTU: 1300}},
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	manager, wireguard := dryPairRuntime(store, client)
	if err := manager.Reconcile(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	runtime := wireguard.Runtimes()[pair.ID]
	if runtime.Request.NamespacePID != 4242 || runtime.Request.Interface.Name != pair.InterfaceName ||
		runtime.Request.Interface.PrivateKeyPath != keyPath || runtime.Request.Peer.AllowedIP != "fd6d::1/128" ||
		runtime.Request.Peer.Endpoint != "203.0.113.20:51820" || len(runtime.Request.Segments) != 1 ||
		runtime.Request.Segments[0].Name != "vmx9a8f5d987f8" || runtime.Request.Segments[0].Bridge != "vmbcc000000" {
		t.Fatalf("WireGuard request = %#v", runtime.Request)
	}
	if strings.Contains(fmt.Sprintf("%#v", runtime.Request), privateMaterial) {
		t.Fatal("private key material appeared in typed request")
	}
	updated, err := store.NetworkPair(t.Context(), pair.ID)
	if err != nil || updated.ApplyState != domain.PairApplied || updated.NamespacePID != 4242 {
		t.Fatalf("updated pair = %#v, %v", updated, err)
	}
	updatedNetwork, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || updatedNetwork.NamespacePID != 4242 || client.Namespaces()[4242].Owner != network.ID {
		t.Fatalf("network namespace = %#v, namespaces=%#v, err=%v", updatedNetwork, client.Namespaces(), err)
	}
}

func TestPairReconcileCreatesPairNamespaceWithoutVM(t *testing.T) {
	store := state.MustNew(t.TempDir())
	now := time.Now().UTC()
	network := domain.Network{ID: "cc000000-0000-4000-8000-000000000011", Name: "fabric", Bridge: "vmbcc000001", MTU: 1300, CreatedAt: now}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "private.key")
	if err := os.WriteFile(keyPath, []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000012", ProtocolVersion: 2, LocalNetworkID: network.ID,
		Role: domain.PairResponder, PrivateKeyPath: keyPath, PublicKey: "local-public",
		RemotePublicKey: "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=",
		LocalAddress:    "fd6d::1/127", RemoteAddress: "fd6d::/127", ListenPort: 51820,
		RemoteEndpoint: "172.16.1.36:51820", PersistentKeepalive: 25, WireGuardMTU: 1380,
		InterfaceName: "vmpbb000000", ExchangeState: domain.PairConfigured, ApplyState: domain.PairApplied,
		OfferDigest: "digest", Segments: []domain.PairSegment{{PairID: "bb000000-0000-4000-8000-000000000012", NetworkID: network.ID, NetworkName: "fabric", SegmentID: "bb000000-0000-4000-8000-000000000012", VNI: 7700, Port: 4789, MTU: 1300}}, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.SetNextPID(4343)
	manager, _ := dryPairRuntime(store, client)
	if err := manager.Reconcile(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	updated, err := store.NetworkPair(t.Context(), pair.ID)
	if err != nil {
		t.Fatal(err)
	}
	if client.Namespaces()[4343].Owner != network.ID || updated.NamespacePID != 4343 || updated.ApplyState != domain.PairApplied || updated.ListenPort != 0 {
		t.Fatalf("pair namespace was not retained: namespaces=%#v pair=%#v", client.Namespaces(), updated)
	}
}

func TestPairReconcileRequiresExplicitHostPrivilege(t *testing.T) {
	manager, _ := dryPairRuntime(state.MustNew(t.TempDir()), ipdry.New())
	manager.EffectiveUID = func() int { return 1000 }
	err := manager.Reconcile(t.Context(), domain.NetworkPair{ExchangeState: domain.PairConfigured, RemotePublicKey: "peer"})
	if err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("Reconcile error = %v", err)
	}
}

func TestPairObservationSeparatesRuntimeFromHandshakeAndTraffic(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "cc000000-0000-4000-8000-000000000021", Name: "lab", Bridge: "vmbcc000002", MTU: 1300, NamespacePID: 4242, CreatedAt: time.Now().UTC()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000022", ProtocolVersion: 2, LocalNetworkID: network.ID,
		RemotePublicKey: "remote-public", LocalAddress: "fd6d::/127", RemoteAddress: "fd6d::1/127",
		WireGuardMTU: 1380, InterfaceName: "vmpbb000002", NamespacePID: 4242,
		ExchangeState: domain.PairConfigured,
		Segments: []domain.PairSegment{{PairID: "bb000000-0000-4000-8000-000000000022", NetworkID: network.ID,
			NetworkName: "lab", SegmentID: "bb000000-0000-4000-8000-000000000022", VNI: 7700, Port: 4789, MTU: 1300}},
	}
	client := ipdry.New()
	client.AddNamespace(4242, network.ID)
	manager, wireguard := dryPairRuntime(store, client)
	wireguard.SetObservation(pair.ID, toolwireguard.Observation{
		Runtime: toolwireguard.RuntimeReady, ObservedEndpoint: "10.0.0.20:51820",
		LatestHandshake: time.Unix(1786982400, 0).UTC(), ReceivedBytes: 1234, TransmittedBytes: 5678,
	})
	observation, err := manager.ObservePair(t.Context(), pair)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Runtime != domain.PairRuntimeReady || observation.LatestHandshake.IsZero() ||
		observation.ReceivedBytes != 1234 || observation.TransmittedBytes != 5678 ||
		observation.ObservedEndpoint != "10.0.0.20:51820" {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestPairObservationDoesNotTreatSavedApplyAsRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	manager, _ := dryPairRuntime(store, ipdry.New())
	observation, err := manager.ObservePair(t.Context(), domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000023", ProtocolVersion: 2, LocalNetworkID: "network-id",
		ExchangeState: domain.PairConfigured, ApplyState: domain.PairApplied, NamespacePID: 4242,
		Segments: []domain.PairSegment{{NetworkName: "lab"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Runtime != domain.PairRuntimeAbsent || observation.Detail != "pair namespace is absent" {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestPairRemovalRetainsNamespaceUsedByMachine(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{NICs: []domain.RuntimeNIC{{NetworkID: network.ID, Tap: "vmttest", NamespacePID: 4242}}},
	}); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.AddNamespace(4242, network.ID)
	manager, _ := dryPairRuntime(store, client)
	pair := domain.NetworkPair{ID: "pair-id", LocalNetworkID: network.ID, NamespacePID: 4242, InterfaceName: "vmppair"}
	if err := manager.Remove(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	if !client.Namespaces()[4242].Alive {
		t.Fatalf("pair removal stopped machine namespace: %#v", client.Namespaces())
	}
	got, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || got.NamespacePID != 4242 {
		t.Fatalf("network after pair removal = %#v, %v", got, err)
	}
}

func TestPairRemovalStopsUnusedNetworkNamespace(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.AddNamespace(4242, network.ID)
	manager, _ := dryPairRuntime(store, client)
	pair := domain.NetworkPair{ID: "pair-id", LocalNetworkID: network.ID, NamespacePID: 4242, InterfaceName: "vmppair"}
	if err := manager.Remove(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	if client.Namespaces()[4242].Alive {
		t.Fatalf("namespace was not stopped: %#v", client.Namespaces())
	}
	got, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || got.NamespacePID != 0 {
		t.Fatalf("network after pair removal = %#v, %v", got, err)
	}
}

func TestPairRemovalReportsNamespaceStopFailureWithoutClearingSavedPID(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500, NamespacePID: 4242}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.AddNamespace(4242, network.ID)
	stopErr := errors.New("stop namespace")
	client.AddFault(ipdry.Fault{Operation: toolip.OperationStopNamespace, Err: stopErr})
	manager, _ := dryPairRuntime(store, client)
	pair := domain.NetworkPair{ID: "pair-id", LocalNetworkID: network.ID, NamespacePID: 4242, InterfaceName: "vmppair"}

	err := manager.Remove(t.Context(), pair)
	if !errors.Is(err, stopErr) {
		t.Fatalf("Remove error = %v, want namespace stop failure", err)
	}
	want := "could not remove network pair runtime\n" +
		"  pair: pair-id\n" +
		"  interface: vmppair\n" +
		"  hint: run `vm --state-dir " + fmt.Sprintf("%q", store.Dir()) + " network pair inspect pair-id` and retry removal"
	if got := err.Error(); got != want {
		t.Fatalf("Remove error = %q, want %q", got, want)
	}
	got, resolveErr := store.ResolveNetwork(t.Context(), network.ID)
	if resolveErr != nil || got.NamespacePID != 4242 {
		t.Fatalf("saved network = %#v, %v", got, resolveErr)
	}
}

func TestPairRemovalDoesNotEnterReusedNamespacePID(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	client := ipdry.New()
	client.AddNamespace(4242, "foreign-owner")
	manager, wireguard := dryPairRuntime(store, client)
	pair := domain.NetworkPair{ID: "pair-id", LocalNetworkID: network.ID, NamespacePID: 4242, InterfaceName: "vmppair"}
	if err := manager.Remove(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	if !client.Namespaces()[4242].Alive || len(wireguard.Actions()) != 1 || wireguard.Actions()[0].Operation != toolwireguard.OperationRemove {
		t.Fatalf("foreign PID handling: actions=%#v namespaces=%#v", wireguard.Actions(), client.Namespaces())
	}
}

func TestPairRemovalStopsBeforeMutationWhenLocalNetworkCannotBeResolved(t *testing.T) {
	store := state.MustNew(t.TempDir())
	manager, wireguard := dryPairRuntime(store, ipdry.New())
	pair := domain.NetworkPair{ID: "pair-id", LocalNetworkID: "missing-network", InterfaceName: "vmppair"}
	err := manager.Remove(t.Context(), pair)
	if err == nil {
		t.Fatal("Remove error = nil")
	}
	if len(wireguard.Actions()) != 0 {
		t.Fatalf("WireGuard mutated before network resolution: %#v", wireguard.Actions())
	}
	want := "could not remove network pair runtime\n" +
		"  pair: pair-id\n" +
		"  interface: vmppair\n" +
		"  hint: run `vm --state-dir " + fmt.Sprintf("%q", store.Dir()) + " network pair inspect pair-id` and retry removal"
	if got := err.Error(); got != want {
		t.Fatalf("Remove error = %q, want %q", got, want)
	}
}

func TestPairRemovalErrorHidesRawCommandAndProvidesAction(t *testing.T) {
	manager := &PairRuntime{namespaceRuntime: &namespaceRuntime{Store: state.MustNew("/var/lib/vm-test")}}
	err := manager.pairRemovalError(domain.NetworkPair{
		ID: "627be640-aea0-4b29-a94a-bc536e93a385", InterfaceName: "vmp627be640",
	}, errors.New("sh -eu -c leaked implementation details"))
	want := "could not remove network pair runtime\n" +
		"  pair: 627be640-aea0-4b29-a94a-bc536e93a385\n" +
		"  interface: vmp627be640\n" +
		"  hint: run `vm --state-dir \"/var/lib/vm-test\" network pair inspect 627be640-aea0-4b29-a94a-bc536e93a385` and retry removal"
	if err.Error() != want {
		t.Fatalf("removal error = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, errors.Unwrap(err)) || strings.Contains(err.Error(), "sh -eu") {
		t.Fatalf("removal error did not preserve and hide cause: %q", err)
	}
}

func TestPairReconcilePortCollisionHidesRawCommandAndProvidesAction(t *testing.T) {
	manager := &PairRuntime{namespaceRuntime: &namespaceRuntime{Store: state.MustNew("/var/lib/vm-test")}}
	pair := domain.NetworkPair{
		ID: "df09da05-1673-4605-b416-a33c2d78f2c5", InterfaceName: "vmpdf09da05", ListenPort: 51820,
	}
	cause := &subprocess.Failure{Err: errors.New("exit status 1"), Output: "Unable to modify interface: Address already in use\n"}
	err := manager.pairReconcileError(pair, cause)
	want := "could not reconcile WireGuard pair\n" +
		"  pair: df09da05-1673-4605-b416-a33c2d78f2c5\n" +
		"  interface: vmpdf09da05\n" +
		"  listen port: 51820\n" +
		"  reason: UDP listen port is already in use\n" +
		"  hint: remove the pair on both hosts, then create a new offer with an unused '--listen-port' and an '--advertise' endpoint routed to it"
	if err.Error() != want {
		t.Fatalf("reconcile error = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, cause) || strings.Contains(err.Error(), "Unable to modify interface") {
		t.Fatalf("reconcile error did not preserve and hide cause: %q", err)
	}
}

func TestPairReconcileRecognizesTypedPortCollision(t *testing.T) {
	manager := &PairRuntime{namespaceRuntime: &namespaceRuntime{Store: state.MustNew("/var/lib/vm-test")}}
	err := manager.pairReconcileError(domain.NetworkPair{
		ID: "pair-id", InterfaceName: "vmppair", ListenPort: 51820,
	}, syscall.EADDRINUSE)
	want := "could not reconcile WireGuard pair\n" +
		"  pair: pair-id\n" +
		"  interface: vmppair\n" +
		"  listen port: 51820\n" +
		"  reason: UDP listen port is already in use\n" +
		"  hint: remove the pair on both hosts, then create a new offer with an unused '--listen-port' and an '--advertise' endpoint routed to it"
	if got := err.Error(); got != want {
		t.Fatalf("reconcile error = %q, want %q", got, want)
	}
}

func TestPairReconcileRetryRetainsRequiredPrivilege(t *testing.T) {
	manager := &PairRuntime{namespaceRuntime: &namespaceRuntime{Store: state.MustNew("/var/lib/vm-test")}}
	pair := domain.NetworkPair{
		ID: "df09da05-1673-4605-b416-a33c2d78f2c5", InterfaceName: "vmpdf09da05", ListenPort: 51821,
	}
	err := manager.pairReconcileError(pair, &subprocess.Failure{Err: errors.New("exit status 1"), Output: "another failure\n"})
	want := "could not reconcile WireGuard pair\n" +
		"  pair: df09da05-1673-4605-b416-a33c2d78f2c5\n" +
		"  interface: vmpdf09da05\n" +
		"  listen port: 51821\n" +
		"  hint: retry with `sudo vm --state-dir \"/var/lib/vm-test\" network pair reconcile df09da05-1673-4605-b416-a33c2d78f2c5`"
	if err.Error() != want {
		t.Fatalf("reconcile error = %q, want %q", err.Error(), want)
	}
}
