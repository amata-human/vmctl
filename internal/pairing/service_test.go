// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

type endpointCheckFunc func(netip.AddrPort) error

func (fn endpointCheckFunc) Check(endpoint netip.AddrPort) error { return fn(endpoint) }

type privateKeyPathOverrideStore struct {
	*state.Store
	privateKeyPath string
}

func (s *privateKeyPathOverrideStore) NetworkPair(ctx context.Context, target string) (domain.NetworkPair, error) {
	pair, err := s.Store.NetworkPair(ctx, target)
	if err != nil {
		return domain.NetworkPair{}, err
	}
	pair.PrivateKeyPath = s.privateKeyPath
	return pair, nil
}

func addPairNetwork(t *testing.T, store *state.Store, id, name string, mtu int) domain.Network {
	t.Helper()
	network := domain.Network{ID: id, Name: name, Bridge: "vmb" + id[:8], MTU: mtu, CreatedAt: time.Now().UTC()}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	return network
}

func TestOfferAcceptCompletePairsNetworksAndPersistsOnlyPrivateKeyPath(t *testing.T) {
	offerStore := state.MustNew(filepath.Join(t.TempDir(), "offer"))
	acceptStore := state.MustNew(filepath.Join(t.TempDir(), "accept"))
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "remote-lab", 1300)
	now := func() time.Time { return time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC) }
	offerService := PairingService{Store: offerStore, Now: now}
	acceptService := PairingService{Store: acceptStore, Now: now}

	offerPair, offer, err := offerService.Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	private, err := os.ReadFile(offerPair.PrivateKeyPath)
	if err != nil || string(private) == "" {
		t.Fatalf("private key artifact = %q, %v", private, err)
	}
	info, err := os.Stat(offerPair.PrivateKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %o", info.Mode().Perm())
	}
	if offer.Network.Name != "lab" || offer.Segment.ID != offer.PairID || offer.Segment.VNI == 0 {
		t.Fatalf("derived offer = %#v", offer)
	}

	acceptPair, response, err := acceptService.Accept(t.Context(), acceptNetwork, offer, AcceptOptions{PersistentKeepalive: 25})
	if err != nil {
		t.Fatal(err)
	}
	if acceptPair.LocalAddress != offerPair.RemoteAddress || acceptPair.RemoteAddress != offerPair.LocalAddress {
		t.Fatalf("pair addresses do not mirror: offer=%#v accept=%#v", offerPair, acceptPair)
	}
	if acceptPair.ListenPort != 0 || acceptPair.RemoteNetworkName != "lab" {
		t.Fatalf("responder pair = %#v", acceptPair)
	}
	completed, err := offerService.Complete(t.Context(), offerNetwork, response)
	if err != nil {
		t.Fatal(err)
	}
	if completed.RemotePublicKey != acceptPair.PublicKey || completed.ExchangeState != domain.PairConfigured || completed.RemoteNetworkName != "remote-lab" {
		t.Fatalf("completed pair = %#v", completed)
	}
	encoded, err := EncodeOffer(offer)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encoded, strings.TrimSpace(string(private))) || strings.Contains(response.PublicKey, strings.TrimSpace(string(private))) {
		t.Fatal("private key escaped into public material")
	}
}

func TestAdvertisingResponderUsesAdvertisedEndpointPort(t *testing.T) {
	offerStore := state.MustNew(filepath.Join(t.TempDir(), "offer"))
	acceptStore := state.MustNew(filepath.Join(t.TempDir(), "accept"))
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "fabric", 1300)
	_, offer, err := (PairingService{Store: offerStore}).Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	pair, _, err := (PairingService{Store: acceptStore}).Accept(t.Context(), acceptNetwork, offer, AcceptOptions{Endpoint: "10.0.0.20:51999"})
	if err != nil {
		t.Fatal(err)
	}
	if pair.ListenPort != 51999 {
		t.Fatalf("advertising responder listen port = %d", pair.ListenPort)
	}
}

func TestAcceptRetryRejectsChangedTransportSettings(t *testing.T) {
	offerStore := state.MustNew(filepath.Join(t.TempDir(), "offer"))
	acceptStore := state.MustNew(filepath.Join(t.TempDir(), "accept"))
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "remote-fabric", 1300)
	_, offer, err := (PairingService{Store: offerStore}).Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	service := PairingService{Store: acceptStore}
	pair, _, err := service.Accept(t.Context(), acceptNetwork, offer, AcceptOptions{PersistentKeepalive: 25})
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = service.Accept(t.Context(), acceptNetwork, offer, AcceptOptions{PersistentKeepalive: 15})
	want := "network pair acceptance uses different transport settings\n" +
		"  pair: " + pair.ID + "\n" +
		"  saved listen port: automatic\n" +
		"  requested listen port: automatic\n" +
		"  saved persistent keepalive: 25\n" +
		"  requested persistent keepalive: 15\n" +
		"  hint: remove the existing pair before changing responder transport settings"
	if err == nil || err.Error() != want {
		t.Fatalf("Accept retry error = %q, want %q", err, want)
	}
}

func TestCompleteRetryRejectsChangedResponseEndpoint(t *testing.T) {
	offerStore := state.MustNew(filepath.Join(t.TempDir(), "offer"))
	acceptStore := state.MustNew(filepath.Join(t.TempDir(), "accept"))
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "remote-fabric", 1300)
	offerService := PairingService{Store: offerStore}
	_, offer, err := offerService.Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	_, response, err := (PairingService{Store: acceptStore}).Accept(t.Context(), acceptNetwork, offer, AcceptOptions{Endpoint: "10.0.0.20:51820"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := offerService.Complete(t.Context(), offerNetwork, response)
	if err != nil {
		t.Fatal(err)
	}
	response.Endpoint = "10.0.0.20:51821"

	_, err = offerService.Complete(t.Context(), offerNetwork, response)
	want := "network pair is already configured with a different peer\n" +
		"  pair: " + pair.ID + "\n" +
		"  local network: fabric\n" +
		"  hint: remove the existing pair on both hosts before creating another one"
	if err == nil || err.Error() != want {
		t.Fatalf("Complete retry error = %q, want %q", err, want)
	}
}

func TestPairingServiceRejectsInvalidEndpoints(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric", 1300)
	service := PairingService{Store: store}
	_, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "fabric.example:51820"})
	want := "advertised endpoint is invalid\n" +
		"  received endpoint: fabric.example:51820\n" +
		"  expected format: <numeric-IP>:<port>\n" +
		"  system error: ParseAddr(\"fabric.example\"): unexpected character (at \"fabric.example\")"
	if err == nil || err.Error() != want {
		t.Fatalf("Offer error = %q, want %q", err, want)
	}
}

func TestAcceptRejectsOccupiedAdvertisedEndpointBeforeSavingPair(t *testing.T) {
	offerStore := state.MustNew(filepath.Join(t.TempDir(), "offer"))
	acceptStore := state.MustNew(filepath.Join(t.TempDir(), "accept"))
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "remote-fabric", 1300)
	_, offer, err := (PairingService{Store: offerStore}).Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	checked := netip.AddrPort{}
	service := PairingService{Store: acceptStore, EndpointCheck: endpointCheckFunc(func(endpoint netip.AddrPort) error {
		checked = endpoint
		return syscall.EADDRINUSE
	})}

	_, _, err = service.Accept(t.Context(), acceptNetwork, offer, AcceptOptions{Endpoint: "10.0.0.20:51999"})
	want := "advertised endpoint is already in use\n" +
		"  advertised endpoint: 10.0.0.20:51999\n" +
		"  check: exact local UDP bind\n" +
		"  hint: choose an unused local address and port for '--advertise'"
	if err == nil || err.Error() != want || checked.String() != "10.0.0.20:51999" {
		t.Fatalf("Accept error = %q, endpoint = %s, want %q", err, checked, want)
	}
	pairs, listErr := acceptStore.ListNetworkPairs(t.Context())
	if listErr != nil || len(pairs) != 0 {
		t.Fatalf("saved pairs = %#v, error = %v", pairs, listErr)
	}
}

func TestAcceptRejectsNetworkMTUMismatch(t *testing.T) {
	offerStore := state.MustNew(filepath.Join(t.TempDir(), "offer"))
	acceptStore := state.MustNew(filepath.Join(t.TempDir(), "accept"))
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "lab", 1400)
	_, offer, err := (PairingService{Store: offerStore}).Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := (PairingService{Store: acceptStore}).Accept(t.Context(), acceptNetwork, offer, AcceptOptions{}); err == nil || !strings.Contains(err.Error(), "network MTUs do not match") {
		t.Fatalf("Accept error = %v", err)
	}
}

func TestCancelAndRemoveDeletePairKeysAndState(t *testing.T) {
	store := state.MustNew(filepath.Join(t.TempDir(), "state"))
	service := PairingService{Store: store, Runtime: &recordingPairRuntime{}}
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	pending, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Cancel(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pending.PrivateKeyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled private key stat error = %v", err)
	}
	if _, err := store.NetworkPair(t.Context(), pending.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("cancelled pair lookup error = %v", err)
	}
	configured, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	configured.ExchangeState = domain.PairConfigured
	if err := store.UpdateNetworkPair(t.Context(), configured); err != nil {
		t.Fatal(err)
	}
	if err := service.Cancel(t.Context(), configured); err == nil {
		t.Fatal("Cancel accepted a configured pair")
	}
	if err := service.Remove(t.Context(), configured); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NetworkPair(t.Context(), configured.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("removed pair lookup error = %v", err)
	}
}

func TestCancelAndRemoveRejectPrivateKeyPathOutsideState(t *testing.T) {
	tests := []struct {
		name      string
		configure bool
		remove    func(context.Context, PairingService, domain.NetworkPair) error
	}{
		{name: "cancel", remove: func(ctx context.Context, service PairingService, pair domain.NetworkPair) error {
			return service.Cancel(ctx, pair)
		}},
		{name: "remove", configure: true, remove: func(ctx context.Context, service PairingService, pair domain.NetworkPair) error {
			return service.Remove(ctx, pair)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			store := state.MustNew(filepath.Join(root, "state"))
			network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
			pair, _, err := (PairingService{Store: store}).Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
			if err != nil {
				t.Fatal(err)
			}
			if test.configure {
				pair.ExchangeState = domain.PairConfigured
				if err := store.UpdateNetworkPair(t.Context(), pair); err != nil {
					t.Fatal(err)
				}
			}
			victimPath := filepath.Join(root, "unrelated-private.key")
			if err := os.WriteFile(victimPath, []byte("must remain"), 0o600); err != nil {
				t.Fatal(err)
			}
			runtime := &recordingPairRuntime{}
			service := PairingService{
				Store:   &privateKeyPathOverrideStore{Store: store, privateKeyPath: victimPath},
				Runtime: runtime,
			}

			err = test.remove(t.Context(), service, pair)
			expectedPath := filepath.Join(store.Dir(), "pairs", pair.ID, "private.key")
			want := "network pair private key path is invalid\n" +
				"  pair: " + pair.ID + "\n" +
				"  saved path: " + victimPath + "\n" +
				"  expected path: " + expectedPath + "\n" +
				"  hint: inspect the saved network pair and repair its private-key path before retrying removal"
			if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
				t.Fatalf("%s error = %q, want %q", test.name, err, want)
			}
			if runtime.removes != 0 {
				t.Fatalf("runtime removals = %d, want none before path validation", runtime.removes)
			}
			if content, readErr := os.ReadFile(victimPath); readErr != nil || string(content) != "must remain" {
				t.Fatalf("outside file = %q, %v; want retained", content, readErr)
			}
			if _, statErr := os.Stat(pair.PrivateKeyPath); statErr != nil {
				t.Fatalf("canonical private key was changed: %v", statErr)
			}
			if _, lookupErr := store.NetworkPair(t.Context(), pair.ID); lookupErr != nil {
				t.Fatalf("pair was removed after rejected path: %v", lookupErr)
			}
		})
	}
}

func TestCancelRejectsSymlinkedPairDirectoryWithoutFollowingIt(t *testing.T) {
	root := t.TempDir()
	store := state.MustNew(filepath.Join(root, "state"))
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	service := PairingService{Store: store}
	pair, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	pairDirectory := filepath.Dir(pair.PrivateKeyPath)
	if err := os.Remove(pair.PrivateKeyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(pairDirectory); err != nil {
		t.Fatal(err)
	}
	outsideDirectory := filepath.Join(root, "outside")
	if err := os.Mkdir(outsideDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	victimPath := filepath.Join(outsideDirectory, "private.key")
	if err := os.WriteFile(victimPath, []byte("must remain"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDirectory, pairDirectory); err != nil {
		t.Fatal(err)
	}

	err = service.Cancel(t.Context(), pair)
	if err == nil || !diagnostic.IsCode(err, diagnostic.CodeCorrupt) || !strings.Contains(err.Error(), "private key directory cannot be opened") {
		t.Fatalf("Cancel error = %v, want unsafe-directory diagnostic", err)
	}
	if content, readErr := os.ReadFile(victimPath); readErr != nil || string(content) != "must remain" {
		t.Fatalf("symlink target = %q, %v; want retained", content, readErr)
	}
	if _, lookupErr := store.NetworkPair(t.Context(), pair.ID); lookupErr != nil {
		t.Fatalf("pair was removed after unsafe directory: %v", lookupErr)
	}
}
