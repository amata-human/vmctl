// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pairing"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type OfferNetworkPair func(context.Context, OfferNetworkPairRequest) (OfferNetworkPairResponse, error)
type AcceptNetworkPair func(context.Context, AcceptNetworkPairRequest) (AcceptNetworkPairResponse, error)
type CompleteNetworkPair func(context.Context, CompleteNetworkPairRequest) (CompleteNetworkPairResponse, error)
type ListNetworkPairs func(context.Context, ListNetworkPairsRequest) (ListNetworkPairsResponse, error)
type InspectNetworkPair func(context.Context, PairTargetRequest) (PairStatusResponse, error)
type HintNetworkPair func(context.Context, PairTargetRequest) (PairHintResponse, error)
type ReconcileNetworkPair func(context.Context, PairTargetRequest) (PairStatusResponse, error)
type CancelNetworkPair func(context.Context, PairTargetRequest) (PairResponse, error)
type RemoveNetworkPair func(context.Context, PairTargetRequest) (PairResponse, error)
type ListPairEndpoints func(context.Context, ListPairEndpointsRequest) (ListPairEndpointsResponse, error)

type ResolvePair func(context.Context, string) (domain.NetworkPair, error)
type OfferResolvedPair func(context.Context, domain.Network, pairing.OfferOptions) (domain.NetworkPair, pairing.Offer, error)
type AcceptResolvedPair func(context.Context, domain.Network, pairing.Offer, pairing.AcceptOptions) (domain.NetworkPair, pairing.Response, error)
type CompleteResolvedPair func(context.Context, domain.Network, pairing.Response) (domain.NetworkPair, error)
type ListResolvedPairs func(context.Context) ([]pairing.PairStatus, error)
type InspectResolvedPair func(context.Context, string) (pairing.PairStatus, error)
type HintResolvedPair func(context.Context, string) (pairing.RepairHint, error)
type ReconcileResolvedPair func(context.Context, string) (pairing.PairStatus, error)
type ChangeResolvedPair func(context.Context, domain.NetworkPair) error

type PairingService struct {
	Offer     OfferNetworkPair
	Accept    AcceptNetworkPair
	Complete  CompleteNetworkPair
	Endpoints ListPairEndpoints
	List      ListNetworkPairs
	Inspect   InspectNetworkPair
	Hint      HintNetworkPair
	Reconcile ReconcileNetworkPair
	Cancel    CancelNetworkPair
	Remove    RemoveNetworkPair
}

type PairingServiceConfig struct {
	VMDConfig         vmdconfig.VMDConfig
	ResolveNetwork    ResolveNetworkTarget
	ResolvePair       ResolvePair
	OfferResolved     OfferResolvedPair
	AcceptResolved    AcceptResolvedPair
	CompleteResolved  CompleteResolvedPair
	ListResolved      ListResolvedPairs
	InspectResolved   InspectResolvedPair
	HintResolved      HintResolvedPair
	ReconcileResolved ReconcileResolvedPair
	CancelResolved    ChangeResolvedPair
	RemoveResolved    ChangeResolvedPair
	DiscoverEndpoints DiscoverPairEndpoints
}

type OfferNetworkPairRequest struct {
	Network string
	Options pairing.OfferOptions
}

type OfferNetworkPairResponse struct {
	Network domain.Network
	Pair    domain.NetworkPair
	Offer   pairing.Offer
}

type AcceptNetworkPairRequest struct {
	Network string
	Offer   pairing.Offer
	Options pairing.AcceptOptions
}

type AcceptNetworkPairResponse struct {
	Network        domain.Network
	Pair           domain.NetworkPair
	Response       pairing.Response
	RuntimeWarning error
}

type CompleteNetworkPairRequest struct {
	Network  string
	Response pairing.Response
}

type CompleteNetworkPairResponse struct {
	Network        domain.Network
	Pair           domain.NetworkPair
	RuntimeWarning error
}

type ListNetworkPairsRequest struct{}

type ListNetworkPairsResponse struct {
	Statuses []pairing.PairStatus
}

type PairTargetRequest struct {
	Target string
}

type PairStatusResponse struct {
	Status pairing.PairStatus
}

type PairHintResponse struct {
	Hint pairing.RepairHint
}

type PairResponse struct {
	Pair domain.NetworkPair
}

type ListPairEndpointsRequest struct {
	Port int
}

type ListPairEndpointsResponse struct {
	Candidates []pairing.EndpointCandidate
}

func NewPairingService(config PairingServiceConfig) PairingService {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	service := pairingApplication{config: config}
	return PairingService{
		Offer: service.offer, Accept: service.accept, Complete: service.complete,
		Endpoints: service.endpoints, List: service.list, Inspect: service.inspect,
		Hint: service.hint, Reconcile: service.reconcile, Cancel: service.cancel,
		Remove: service.remove,
	}
}

type pairingApplication struct {
	config PairingServiceConfig
}

func (s pairingApplication) offer(ctx context.Context, request OfferNetworkPairRequest) (OfferNetworkPairResponse, error) {
	network, err := s.resolveNetwork(ctx, request.Network, "offer")
	if err != nil {
		return OfferNetworkPairResponse{}, err
	}
	pair, offer, err := s.config.OfferResolved(ctx, network, request.Options)
	return OfferNetworkPairResponse{Network: network, Pair: pair, Offer: offer}, err
}

func (s pairingApplication) accept(ctx context.Context, request AcceptNetworkPairRequest) (AcceptNetworkPairResponse, error) {
	network, err := s.resolveNetwork(ctx, request.Network, "accept")
	if err != nil {
		return AcceptNetworkPairResponse{}, err
	}
	pair, response, err := s.config.AcceptResolved(ctx, network, request.Offer, request.Options)
	result := AcceptNetworkPairResponse{Network: network, Pair: pair, Response: response}
	if err == nil {
		result.RuntimeWarning = s.tryReconcile(ctx, pair)
	}
	return result, err
}

func (s pairingApplication) complete(ctx context.Context, request CompleteNetworkPairRequest) (CompleteNetworkPairResponse, error) {
	network, err := s.resolveNetwork(ctx, request.Network, "complete")
	if err != nil {
		return CompleteNetworkPairResponse{}, err
	}
	pair, err := s.config.CompleteResolved(ctx, network, request.Response)
	result := CompleteNetworkPairResponse{Network: network, Pair: pair}
	if err == nil {
		result.RuntimeWarning = s.tryReconcile(ctx, pair)
	}
	return result, err
}

func (s pairingApplication) endpoints(_ context.Context, request ListPairEndpointsRequest) (ListPairEndpointsResponse, error) {
	if s.config.DiscoverEndpoints == nil {
		return ListPairEndpointsResponse{}, unavailablePairOperation("list endpoints")
	}
	candidates, err := s.config.DiscoverEndpoints(request.Port)
	return ListPairEndpointsResponse{Candidates: candidates}, err
}

func (s pairingApplication) list(ctx context.Context, _ ListNetworkPairsRequest) (ListNetworkPairsResponse, error) {
	if s.config.ListResolved == nil {
		return ListNetworkPairsResponse{}, unavailablePairOperation("list")
	}
	statuses, err := s.config.ListResolved(ctx)
	return ListNetworkPairsResponse{Statuses: statuses}, err
}

func (s pairingApplication) inspect(ctx context.Context, request PairTargetRequest) (PairStatusResponse, error) {
	if s.config.InspectResolved == nil {
		return PairStatusResponse{}, unavailablePairOperation("inspect")
	}
	status, err := s.config.InspectResolved(ctx, request.Target)
	return PairStatusResponse{Status: status}, err
}

func (s pairingApplication) hint(ctx context.Context, request PairTargetRequest) (PairHintResponse, error) {
	if s.config.HintResolved == nil {
		return PairHintResponse{}, unavailablePairOperation("hint")
	}
	hint, err := s.config.HintResolved(ctx, request.Target)
	return PairHintResponse{Hint: hint}, err
}

func (s pairingApplication) reconcile(ctx context.Context, request PairTargetRequest) (PairStatusResponse, error) {
	if s.config.ReconcileResolved == nil {
		return PairStatusResponse{}, unavailablePairOperation("reconcile")
	}
	status, err := s.config.ReconcileResolved(ctx, request.Target)
	return PairStatusResponse{Status: status}, err
}

func (s pairingApplication) cancel(ctx context.Context, request PairTargetRequest) (PairResponse, error) {
	return s.change(ctx, request.Target, "cancel", s.config.CancelResolved, false)
}

func (s pairingApplication) remove(ctx context.Context, request PairTargetRequest) (PairResponse, error) {
	return s.change(ctx, request.Target, "remove", s.config.RemoveResolved, true)
}

func (s pairingApplication) change(ctx context.Context, target, operation string, change ChangeResolvedPair, timeout bool) (PairResponse, error) {
	if s.config.ResolvePair == nil || change == nil {
		return PairResponse{}, unavailablePairOperation(operation)
	}
	pair, err := s.config.ResolvePair(ctx, target)
	if err != nil {
		return PairResponse{}, err
	}
	opCtx := ctx
	cancel := func() {}
	if timeout {
		opCtx, cancel = context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	}
	defer cancel()
	err = change(opCtx, pair)
	return PairResponse{Pair: pair}, err
}

func (s pairingApplication) resolveNetwork(ctx context.Context, target, operation string) (domain.Network, error) {
	if s.config.ResolveNetwork == nil {
		return domain.Network{}, unavailablePairOperation(operation)
	}
	return s.config.ResolveNetwork(ctx, target)
}

func (s pairingApplication) tryReconcile(ctx context.Context, pair domain.NetworkPair) error {
	if s.config.ReconcileResolved == nil {
		return unavailablePairOperation("reconcile configured pair")
	}
	_, err := s.config.ReconcileResolved(ctx, pair.ID)
	return err
}

func unavailablePairOperation(operation string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair operation is unavailable", Fields: []diagnostic.Field{{Label: "operation", Value: operation}}}
}
