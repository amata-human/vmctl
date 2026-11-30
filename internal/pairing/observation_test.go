// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type observingPairRuntime struct {
	reconciled []domain.NetworkPair
	observed   []domain.NetworkPair
	result     domain.PairObservation
	err        error
	deadline   bool
}

func (r *observingPairRuntime) Reconcile(_ context.Context, pair domain.NetworkPair) error {
	r.reconciled = append(r.reconciled, pair)
	return nil
}

func (*observingPairRuntime) Remove(context.Context, domain.NetworkPair) error { return nil }

func (r *observingPairRuntime) ObservePair(ctx context.Context, pair domain.NetworkPair) (domain.PairObservation, error) {
	r.observed = append(r.observed, pair)
	_, r.deadline = ctx.Deadline()
	return r.result, r.err
}

func addObservedPair(t *testing.T, store *state.Store, id, networkID, networkName string, exchange domain.PairExchangeState) domain.NetworkPair {
	return addObservedPairVersion(t, store, id, networkID, networkName, exchange, 2)
}

func addObservedPairVersion(t *testing.T, store *state.Store, id, networkID, networkName string, exchange domain.PairExchangeState, version int) domain.NetworkPair {
	t.Helper()
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	if err := store.AddNetwork(t.Context(), domain.Network{ID: networkID, Name: networkName, Bridge: "vmbfabric", MTU: 1300, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: id, ProtocolVersion: version, LocalNetworkID: networkID, Role: domain.PairOfferer,
		ExchangeState: exchange, ApplyState: domain.PairNotApplied, CreatedAt: now, UpdatedAt: now,
		Segments: []domain.PairSegment{{PairID: id, NetworkID: networkID, NetworkName: networkName, SegmentID: id, VNI: 7700, Port: 4789, MTU: 1300}},
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	return pair
}

func TestPairingServiceListsAndInspectsFreshRuntime(t *testing.T) {
	store := state.MustNew(t.TempDir())
	pair := addObservedPair(t, store, "bb000000-0000-4000-8000-000000000002", "network-id", "fabric", domain.PairConfigured)
	observedAt := time.Date(2026, 8, 18, 13, 0, 0, 0, time.UTC)
	runtime := &observingPairRuntime{result: domain.PairObservation{
		Runtime: domain.PairRuntimeReady, LatestHandshake: observedAt.Add(-time.Minute), ObservedAt: observedAt,
	}}
	service := NewService(store, runtime)

	statuses, err := service.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || !reflect.DeepEqual(statuses[0], PairStatus{Configuration: pair, Runtime: runtime.result}) {
		t.Fatalf("List() = %#v", statuses)
	}
	status, err := service.Inspect(t.Context(), pair.ID[:8])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(status, statuses[0]) || len(runtime.observed) != 2 || !runtime.deadline {
		t.Fatalf("Inspect() = %#v, observed = %#v, deadline = %t", status, runtime.observed, runtime.deadline)
	}
}

func TestPairingServiceReportsUnavailableObservation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	pair := addObservedPair(t, store, "bb000000-0000-4000-8000-000000000002", "network-id", "fabric", domain.PairConfigured)
	now := time.Date(2026, 8, 18, 13, 0, 0, 0, time.UTC)
	service := NewService(store, nil)
	service.Now = func() time.Time { return now }

	status, err := service.Inspect(t.Context(), pair.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.PairObservation{Runtime: domain.PairRuntimeUnknown, Detail: "pair runtime is unavailable", ObservedAt: now}
	if status.Configuration.ID != pair.ID || !reflect.DeepEqual(status.Runtime, want) {
		t.Fatalf("Inspect() = %#v, want runtime %#v", status, want)
	}
}

func TestPairingServiceReturnsRuntimeObservationError(t *testing.T) {
	store := state.MustNew(t.TempDir())
	pair := addObservedPair(t, store, "bb000000-0000-4000-8000-000000000002", "network-id", "fabric", domain.PairConfigured)
	sentinel := errors.New("namespace inspection failed")
	runtime := &observingPairRuntime{
		result: domain.PairObservation{Runtime: domain.PairRuntimeUnknown, Detail: "pair namespace could not be inspected"},
		err:    sentinel,
	}
	service := NewService(store, runtime)

	status, err := service.Inspect(t.Context(), pair.ID)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Inspect() error = %v, want %v", err, sentinel)
	}
	if status.Runtime.Runtime != domain.PairRuntimeUnknown || status.Runtime.Detail != runtime.result.Detail {
		t.Fatalf("Inspect() status = %#v", status)
	}
}

func TestPairingServiceReconcilesAndReturnsObservation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	pair := addObservedPair(t, store, "bb000000-0000-4000-8000-000000000002", "network-id", "fabric", domain.PairConfigured)
	runtime := &observingPairRuntime{result: domain.PairObservation{Runtime: domain.PairRuntimeReady, ObservedAt: time.Now().UTC()}}
	service := NewService(store, runtime)

	status, err := service.Reconcile(t.Context(), pair.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Configuration.ID != pair.ID || status.Runtime.Runtime != domain.PairRuntimeReady || len(runtime.reconciled) != 1 || len(runtime.observed) != 1 {
		t.Fatalf("Reconcile() = %#v, reconciled = %#v, observed = %#v", status, runtime.reconciled, runtime.observed)
	}
}

func TestPairingServiceClassifiesRepairHints(t *testing.T) {
	handshake := time.Date(2026, 8, 18, 13, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		version     int
		exchange    domain.PairExchangeState
		observation domain.PairObservation
		want        HintAction
	}{
		{name: "pending exchange", version: 2, exchange: domain.PairOfferPending, observation: domain.PairObservation{Runtime: domain.PairRuntimeAbsent}, want: HintCompleteExchange},
		{name: "legacy pair", version: 1, exchange: domain.PairConfigured, observation: domain.PairObservation{Runtime: domain.PairRuntimePartial}, want: HintRecreatePair},
		{name: "absent runtime", version: 2, exchange: domain.PairConfigured, observation: domain.PairObservation{Runtime: domain.PairRuntimeAbsent}, want: HintReconcileRuntime},
		{name: "partial runtime", version: 2, exchange: domain.PairConfigured, observation: domain.PairObservation{Runtime: domain.PairRuntimePartial}, want: HintReconcileRuntime},
		{name: "unknown runtime", version: 2, exchange: domain.PairConfigured, observation: domain.PairObservation{Runtime: domain.PairRuntimeUnknown}, want: HintInspectRuntime},
		{name: "missing handshake", version: 2, exchange: domain.PairConfigured, observation: domain.PairObservation{Runtime: domain.PairRuntimeReady}, want: HintRepairPeer},
		{name: "observed handshake", version: 2, exchange: domain.PairConfigured, observation: domain.PairObservation{Runtime: domain.PairRuntimeReady, LatestHandshake: handshake}, want: HintNoRepair},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			pair := addObservedPairVersion(t, store, "bb000000-0000-4000-8000-000000000002", "network-id", "fabric", test.exchange, test.version)
			service := NewService(store, &observingPairRuntime{result: test.observation})
			hint, err := service.Hint(t.Context(), pair.ID)
			if err != nil {
				t.Fatal(err)
			}
			if hint.Action != test.want || hint.Status.Configuration.ID != pair.ID || hint.Status.Runtime.Runtime != test.observation.Runtime {
				t.Fatalf("Hint() = %#v, want action %q", hint, test.want)
			}
		})
	}
}
