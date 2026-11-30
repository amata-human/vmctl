// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type countingKeys struct {
	calls int
}

func (k *countingKeys) Generate() (KeyPair, error) {
	k.calls++
	return KeyPair{
		Private: "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=",
		Public:  "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI=",
	}, nil
}

type recordingPairRuntime struct {
	reconciles int
	removes    int
	err        error
}

type failingPairRegistrationStore struct {
	*state.Store
	addErr error
}

func (s *failingPairRegistrationStore) AddNetworkPair(_ context.Context, pair domain.NetworkPair) error {
	if err := os.Remove(pair.PrivateKeyPath); err != nil {
		return err
	}
	if err := os.Mkdir(pair.PrivateKeyPath, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(pair.PrivateKeyPath, "retained"), []byte("force cleanup failure"), 0o600); err != nil {
		return err
	}
	return s.addErr
}

func (r *recordingPairRuntime) Reconcile(context.Context, domain.NetworkPair) error {
	r.reconciles++
	return r.err
}

func (r *recordingPairRuntime) Remove(context.Context, domain.NetworkPair) error {
	r.removes++
	return r.err
}

func (*recordingPairRuntime) ObservePair(context.Context, domain.NetworkPair) (domain.PairObservation, error) {
	return domain.PairObservation{Runtime: domain.PairRuntimeAbsent}, nil
}

func TestOfferGeneratesKeyAndRegistersPair(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	keys := &countingKeys{}
	service := PairingService{Store: store, Keys: keys, NewID: func() (string, error) {
		return "bb000000-0000-4000-8000-000000000002", nil
	}}

	pair, offer, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	if pair.ID != "bb000000-0000-4000-8000-000000000002" || pair.PrivateKeyPath == "" || pair.PublicKey == "" {
		t.Fatalf("pair = %#v", pair)
	}
	if offer.PairID != pair.ID || offer.PublicKey != pair.PublicKey {
		t.Fatalf("offer = %#v, pair = %#v", offer, pair)
	}
	if keys.calls != 1 {
		t.Fatalf("key generation calls = %d, want 1", keys.calls)
	}
	if pairs, err := store.ListNetworkPairs(t.Context()); err != nil || len(pairs) != 1 || pairs[0].ID != pair.ID {
		t.Fatalf("registered pairs = %#v, %v", pairs, err)
	}
}

func TestOfferRejectsConcurrentPairBeforeKeyOrStateMutation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	keys := &countingKeys{}
	service := PairingService{Store: store, Keys: keys, NewID: func() (string, error) {
		return "bb000000-0000-4000-8000-000000000002", nil
	}}
	change, err := service.prepareOffer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	concurrent := change.pair
	concurrent.PublicKey = "other-public-key"
	concurrent.PrivateKeyPath = "/not/generated/by-the-operation"
	concurrent.CreatedAt = time.Now().UTC()
	concurrent.UpdatedAt = concurrent.CreatedAt
	if err := store.AddNetworkPair(t.Context(), concurrent); err != nil {
		t.Fatal(err)
	}

	_, _, err = service.executeOffer(t.Context(), change)
	if !errors.Is(err, ErrPairChanged) {
		t.Fatalf("executeOffer error = %v, want ErrPairChanged", err)
	} else if !diagnostic.IsCode(err, diagnostic.CodeConflict) {
		t.Fatalf("executeOffer error code = %v, want conflict", err)
	}
	want := "network pair changed during the operation\n" +
		"  pair: bb000000-0000-4000-8000-000000000002\n" +
		"  change: local network became paired\n" +
		"  hint: inspect the network pair and retry the operation"
	if err.Error() != want {
		t.Fatalf("executeOffer error = %q, want %q", err, want)
	}
	if keys.calls != 0 {
		t.Fatalf("key generation calls = %d, want 0", keys.calls)
	}
}

func TestOfferRetainsRegistrationAndKeyCleanupFailures(t *testing.T) {
	base := state.MustNew(t.TempDir())
	network := addPairNetwork(t, base, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	registrationErr := errors.New("register pair failed")
	store := &failingPairRegistrationStore{Store: base, addErr: registrationErr}
	service := PairingService{Store: store, Keys: &countingKeys{}, NewID: func() (string, error) {
		return "bb000000-0000-4000-8000-000000000002", nil
	}}
	_, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if !errors.Is(err, registrationErr) {
		t.Fatalf("Offer error = %v, want registration cause", err)
	}
	var structured *diagnostic.Error
	if !errors.As(err, &structured) || len(structured.Related) != 1 || !strings.Contains(err.Error(), "private key could not be removed") {
		t.Fatalf("Offer error = %v", err)
	}
	if pairs, listErr := base.ListNetworkPairs(t.Context()); listErr != nil || len(pairs) != 0 {
		t.Fatalf("pairs after failed registration = %#v, %v", pairs, listErr)
	}
}

func TestCompleteRejectsStateChangeBeforePeerMutation(t *testing.T) {
	offerStore := state.MustNew(t.TempDir())
	acceptStore := state.MustNew(t.TempDir())
	offerNetwork := addPairNetwork(t, offerStore, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	acceptNetwork := addPairNetwork(t, acceptStore, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "remote", 1300)
	offerService := PairingService{Store: offerStore}
	acceptService := PairingService{Store: acceptStore}
	_, offer, err := offerService.Offer(t.Context(), offerNetwork, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	_, response, err := acceptService.Accept(t.Context(), acceptNetwork, offer, AcceptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	change, err := offerService.prepareComplete(t.Context(), offerNetwork, response)
	if err != nil {
		t.Fatal(err)
	}
	if change.pair.RemotePublicKey == "" {
		t.Fatalf("resolved pair = %#v", change.pair)
	}
	changed, err := offerStore.NetworkPair(t.Context(), change.pair.ID)
	if err != nil {
		t.Fatal(err)
	}
	changed.ApplyState = domain.PairApplying
	if err := offerStore.UpdateNetworkPair(t.Context(), changed); err != nil {
		t.Fatal(err)
	}

	if _, err := offerService.executeComplete(t.Context(), change); !errors.Is(err, ErrPairChanged) {
		t.Fatalf("executeComplete error = %v, want ErrPairChanged", err)
	} else if !diagnostic.IsCode(err, diagnostic.CodeConflict) {
		t.Fatalf("executeComplete error code = %v, want conflict", err)
	}
	current, err := offerStore.NetworkPair(t.Context(), changed.ID)
	if err != nil || current.RemotePublicKey != "" {
		t.Fatalf("pair after rejected operation = %#v, %v", current, err)
	}
}

func TestRemoveRuntimeFailurePreservesKeyAndPairForRetry(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	service := PairingService{Store: store}
	pair, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	pair.ExchangeState = domain.PairConfigured
	if err := store.UpdateNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	runtimeErr := errors.New("runtime removal failed")
	runtime := &recordingPairRuntime{err: runtimeErr}
	service.Runtime = runtime
	if err := service.Remove(t.Context(), pair); !errors.Is(err, runtimeErr) {
		t.Fatalf("Remove error = %v", err)
	}
	if runtime.removes != 1 {
		t.Fatalf("runtime removes = %d", runtime.removes)
	}
	if _, err := os.Stat(pair.PrivateKeyPath); err != nil {
		t.Fatalf("private key after runtime failure: %v", err)
	}
	if _, err := store.NetworkPair(t.Context(), pair.ID); err != nil {
		t.Fatalf("pair after runtime failure: %v", err)
	}
}

func TestRemovePendingOfferSkipsRuntimeTeardown(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	runtime := &recordingPairRuntime{}
	service := PairingService{Store: store, Runtime: runtime}
	pair, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}

	if err := service.Remove(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	if runtime.removes != 0 {
		t.Fatalf("runtime removes = %d, want 0", runtime.removes)
	}
}

func TestRemoveConfiguredPairRequiresRuntimeBackend(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := addPairNetwork(t, store, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab", 1300)
	service := PairingService{Store: store}
	pair, _, err := service.Offer(t.Context(), network, OfferOptions{Endpoint: "10.0.0.10:51820"})
	if err != nil {
		t.Fatal(err)
	}
	pair.ExchangeState = domain.PairConfigured
	if err := store.UpdateNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}

	err = service.Remove(t.Context(), pair)
	want := "network pair runtime is unavailable\n" +
		"  pair: " + pair.ID + "\n" +
		"  required runtime: WireGuard\n" +
		"  hint: retry where the network pair runtime is available"
	if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("Remove error = %q, want %q", err, want)
	}
	if _, statErr := os.Stat(pair.PrivateKeyPath); statErr != nil {
		t.Fatalf("private key after rejected removal: %v", statErr)
	}
	if _, lookupErr := store.NetworkPair(t.Context(), pair.ID); lookupErr != nil {
		t.Fatalf("pair after rejected removal: %v", lookupErr)
	}
}
