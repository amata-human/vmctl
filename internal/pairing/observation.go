// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type PairStatus struct {
	Configuration domain.NetworkPair     `json:"configuration"`
	Runtime       domain.PairObservation `json:"runtime"`
}

type HintAction string

const (
	HintCompleteExchange HintAction = "complete-exchange"
	HintRecreatePair     HintAction = "recreate-pair"
	HintReconcileRuntime HintAction = "reconcile-runtime"
	HintInspectRuntime   HintAction = "inspect-runtime"
	HintRepairPeer       HintAction = "repair-peer"
	HintNoRepair         HintAction = "no-repair"
)

type RepairHint struct {
	Status PairStatus
	Action HintAction
}

func (s PairingService) List(ctx context.Context) ([]PairStatus, error) {
	if err := s.validateObservationStore(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pairs, err := s.Store.ListNetworkPairs(ctx)
	if err != nil {
		return nil, err
	}
	statuses := make([]PairStatus, 0, len(pairs))
	for _, pair := range pairs {
		status, err := s.Observe(ctx, pair)
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func (s PairingService) Inspect(ctx context.Context, target string) (PairStatus, error) {
	if err := s.validateObservationStore(); err != nil {
		return PairStatus{}, err
	}
	if target == "" {
		return PairStatus{}, invalidObservation("network pair inspection target is empty")
	}
	if err := ctx.Err(); err != nil {
		return PairStatus{}, err
	}
	pair, err := s.Store.NetworkPair(ctx, target)
	if err != nil {
		return PairStatus{}, err
	}
	return s.Observe(ctx, pair)
}

func (s PairingService) Hint(ctx context.Context, target string) (RepairHint, error) {
	status, err := s.Inspect(ctx, target)
	if err != nil {
		return RepairHint{}, err
	}
	pair, observation := status.Configuration, status.Runtime
	action := HintInspectRuntime
	switch {
	case pair.ProtocolVersion != 2 || len(pair.Segments) != 1 || pair.LocalNetworkID == "":
		action = HintRecreatePair
	case pair.ExchangeState == domain.PairOfferPending:
		action = HintCompleteExchange
	case pair.ExchangeState != domain.PairConfigured:
		action = HintRecreatePair
	case observation.Runtime == domain.PairRuntimeAbsent || observation.Runtime == domain.PairRuntimePartial:
		action = HintReconcileRuntime
	case observation.Runtime == domain.PairRuntimeUnknown:
		action = HintInspectRuntime
	case observation.Runtime == domain.PairRuntimeReady && observation.LatestHandshake.IsZero():
		action = HintRepairPeer
	case observation.Runtime == domain.PairRuntimeReady:
		action = HintNoRepair
	}
	return RepairHint{Status: status, Action: action}, nil
}

func (s PairingService) Observe(ctx context.Context, pair domain.NetworkPair) (PairStatus, error) {
	if pair.ID == "" {
		return PairStatus{}, invalidObservation("network pair identity is empty")
	}
	if err := ctx.Err(); err != nil {
		return PairStatus{}, err
	}
	if s.Runtime == nil {
		return PairStatus{Configuration: pair, Runtime: domain.PairObservation{
			Runtime: domain.PairRuntimeUnknown, Detail: "pair runtime is unavailable", ObservedAt: s.now(),
		}}, nil
	}
	observeContext, cancel := pairContext(ctx, s.ObserveTimeout, vmdconfig.Default().RuntimeObservationTimeout)
	defer cancel()
	observation, err := s.Runtime.ObservePair(observeContext, pair)
	return PairStatus{Configuration: pair, Runtime: observation}, err
}

func (s PairingService) Reconcile(ctx context.Context, target string) (PairStatus, error) {
	if err := ctx.Err(); err != nil {
		return PairStatus{}, err
	}
	change, err := s.prepareReconcile(ctx, target)
	if err != nil {
		return PairStatus{}, err
	}
	reconcileContext, cancel := pairContext(ctx, s.ReconcileTimeout, vmdconfig.Default().ReconciliationTimeout)
	pair, err := s.executeReconcile(reconcileContext, change)
	cancel()
	if err != nil {
		return PairStatus{}, err
	}
	return s.Observe(ctx, pair)
}

func (s PairingService) validateObservationStore() error {
	if s.Store == nil {
		return invalidObservation("network pair store is unavailable")
	}
	return nil
}

func pairContext(ctx context.Context, timeout, fallback time.Duration) (context.Context, context.CancelFunc) {
	if timeout == 0 {
		timeout = fallback
	}
	if timeout < 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func invalidObservation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "network pair observation service is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}
