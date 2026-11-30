// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type ObservationStore interface {
	EnsureDefaultNetwork(context.Context, domain.Network) (domain.Network, error)
	ResolveNetwork(context.Context, string) (domain.Network, error)
	ListNetworks(context.Context) ([]domain.Network, error)
	ListNetworkExports(context.Context) ([]domain.NetworkExport, error)
	NetworkExport(context.Context, string) (domain.NetworkExport, error)
}

type ExportObserver interface {
	Observe(context.Context, domain.Network, domain.NetworkExport) (domain.ExportRuntimeState, error)
}

type Observation struct {
	Network domain.Network
	Export  *domain.NetworkExport
	Runtime domain.ExportRuntimeState
}

type ObservationService struct {
	Store   ObservationStore
	Runtime ExportObserver

	ObserveTimeout time.Duration
	NewID          func() (string, error)
	Now            func() time.Time
}

func NewObservationService(store ObservationStore, runtime ExportObserver, configs ...vmdconfig.VMDConfig) ObservationService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return ObservationService{
		Store: store, Runtime: runtime,
		ObserveTimeout: config.RuntimeObservationTimeout,
		NewID:          identifier.New, Now: time.Now,
	}
}

func (s ObservationService) List(ctx context.Context) ([]Observation, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if _, err := s.ensureDefault(ctx); err != nil {
		return nil, err
	}
	networks, exports, err := s.catalog(ctx)
	if err != nil {
		return nil, err
	}
	exportsByNetwork := make(map[string]domain.NetworkExport, len(exports))
	for _, export := range exports {
		exportsByNetwork[export.NetworkID] = export
	}
	result := make([]Observation, 0, len(networks))
	for _, network := range networks {
		export, ok := exportsByNetwork[network.ID]
		if !ok {
			result = append(result, Observation{Network: network})
			continue
		}
		observed, err := s.observe(ctx, network, export)
		if err != nil {
			return nil, err
		}
		exportCopy := export
		result = append(result, Observation{Network: network, Export: &exportCopy, Runtime: observed})
	}
	return result, nil
}

func (s ObservationService) Inspect(ctx context.Context, target string) (Observation, error) {
	if err := s.validate(); err != nil {
		return Observation{}, err
	}
	if target == "" {
		return Observation{}, invalidObservation("network inspection target is empty")
	}
	network, err := s.resolve(ctx, target)
	if err != nil {
		return Observation{}, err
	}
	export, err := s.Store.NetworkExport(ctx, network.ID)
	if errors.Is(err, identifier.ErrNotFound) {
		return Observation{Network: network}, nil
	}
	if err != nil {
		return Observation{}, err
	}
	observed, err := s.observe(ctx, network, export)
	if err != nil {
		return Observation{}, err
	}
	return Observation{Network: network, Export: &export, Runtime: observed}, nil
}

func (s ObservationService) Reconcile(ctx context.Context) ([]Observation, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	networks, exports, err := s.catalog(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]domain.Network, len(networks))
	for _, network := range networks {
		byID[network.ID] = network
	}
	result := make([]Observation, 0, len(exports))
	for _, export := range exports {
		network, ok := byID[export.NetworkID]
		if !ok {
			continue
		}
		observed, err := s.observe(ctx, network, export)
		if err != nil {
			return nil, err
		}
		exportCopy := export
		result = append(result, Observation{Network: network, Export: &exportCopy, Runtime: observed})
	}
	return result, nil
}

func (s ObservationService) catalog(ctx context.Context) ([]domain.Network, []domain.NetworkExport, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	networks, err := s.Store.ListNetworks(ctx)
	if err != nil {
		return nil, nil, err
	}
	exports, err := s.Store.ListNetworkExports(ctx)
	if err != nil {
		return nil, nil, err
	}
	return networks, exports, nil
}

func (s ObservationService) resolve(ctx context.Context, target string) (domain.Network, error) {
	if target == "default" {
		return s.ensureDefault(ctx)
	}
	if err := ctx.Err(); err != nil {
		return domain.Network{}, err
	}
	return s.Store.ResolveNetwork(ctx, target)
}

func (s ObservationService) ensureDefault(ctx context.Context) (domain.Network, error) {
	if err := ctx.Err(); err != nil {
		return domain.Network{}, err
	}
	id, err := s.NewID()
	if err != nil {
		return domain.Network{}, err
	}
	network := domain.Network{
		ID: id, Name: "default", Bridge: BridgeNameForID(id), MTU: 1500,
		CreatedAt: s.Now().UTC(),
	}
	return s.Store.EnsureDefaultNetwork(ctx, network)
}

func (s ObservationService) observe(ctx context.Context, network domain.Network, export domain.NetworkExport) (domain.ExportRuntimeState, error) {
	if err := ctx.Err(); err != nil {
		return domain.ExportRuntimeAbsent, err
	}
	if s.Runtime == nil {
		return domain.ExportRuntimeAbsent, nil
	}
	observeContext, cancel := observationContext(ctx, s.ObserveTimeout)
	defer cancel()
	observed, err := s.Runtime.Observe(observeContext, network, export)
	if err != nil {
		return domain.ExportRuntimeAbsent, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network export could not be inspected",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}},
			Hint:   fmt.Sprintf("inspect host network state and retry 'vm network inspect %s'", network.Name), Cause: err,
		}
	}
	return observed, nil
}

func (s ObservationService) validate() error {
	if s.Store == nil {
		return invalidObservation("network observation store is unavailable")
	}
	if s.NewID == nil || s.Now == nil {
		return invalidObservation("default network identity allocation is unavailable")
	}
	return nil
}

func observationContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func invalidObservation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "network observation service is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}
