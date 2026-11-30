// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pairing"
)

func TestPairAcceptReturnsRecoverableRuntimeWarning(t *testing.T) {
	reconcileErr := errors.New("simulated runtime privilege failure")
	var actions []string
	service := NewPairingService(PairingServiceConfig{
		ResolveNetwork: func(_ context.Context, target string) (domain.Network, error) {
			actions = append(actions, "resolve "+target)
			return domain.Network{ID: "network-id", Name: "data"}, nil
		},
		AcceptResolved: func(_ context.Context, network domain.Network, _ pairing.Offer, options pairing.AcceptOptions) (domain.NetworkPair, pairing.Response, error) {
			actions = append(actions, "accept "+network.ID)
			if options.ListenPort != 51820 {
				t.Fatalf("accept options = %#v", options)
			}
			return domain.NetworkPair{ID: "pair-id", LocalNetworkID: network.ID}, pairing.Response{PairID: "pair-id"}, nil
		},
		ReconcileResolved: func(_ context.Context, target string) (pairing.PairStatus, error) {
			actions = append(actions, "reconcile "+target)
			return pairing.PairStatus{}, reconcileErr
		},
	})
	response, err := service.Accept(t.Context(), AcceptNetworkPairRequest{
		Network: "data", Offer: pairing.Offer{PairID: "pair-id"}, Options: pairing.AcceptOptions{ListenPort: 51820},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Pair.ID != "pair-id" || response.Network.Name != "data" || !errors.Is(response.RuntimeWarning, reconcileErr) {
		t.Fatalf("response = %#v", response)
	}
	if !reflect.DeepEqual(actions, []string{"resolve data", "accept network-id", "reconcile pair-id"}) {
		t.Fatalf("actions = %#v", actions)
	}
}

func TestPairRemoveResolvesTargetAndOwnsDeadline(t *testing.T) {
	service := NewPairingService(PairingServiceConfig{
		ResolvePair: func(context.Context, string) (domain.NetworkPair, error) {
			return domain.NetworkPair{ID: "pair-id"}, nil
		},
		RemoveResolved: func(ctx context.Context, pair domain.NetworkPair) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("remove context has no deadline")
			}
			if pair.ID != "pair-id" {
				t.Fatalf("pair = %#v", pair)
			}
			return nil
		},
	})
	response, err := service.Remove(t.Context(), PairTargetRequest{Target: "pair"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Pair.ID != "pair-id" {
		t.Fatalf("response = %#v", response)
	}
}
