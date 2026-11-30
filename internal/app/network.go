// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type CreateNetwork func(context.Context, CreateNetworkRequest) (NetworkResponse, error)
type ListNetworks func(context.Context, ListNetworksRequest) (ListNetworksResponse, error)
type InspectNetwork func(context.Context, NetworkTargetRequest) (NetworkObservationResponse, error)
type DestroyNetwork func(context.Context, NetworkTargetRequest) (NetworkResponse, error)
type ExportNetwork func(context.Context, NetworkTargetRequest) (NetworkExportResponse, error)
type UnexportNetwork func(context.Context, NetworkTargetRequest) (NetworkExportResponse, error)
type ReconcileNetworks func(context.Context, ReconcileNetworksRequest) (ListNetworksResponse, error)
type CreateNetworkLink func(context.Context, CreateNetworkLinkRequest) (NetworkLinkResponse, error)
type ListNetworkLinks func(context.Context, ListNetworkLinksRequest) (ListNetworkLinksResponse, error)
type InspectNetworkLink func(context.Context, NetworkLinkTargetRequest) (NetworkLinkResponse, error)
type ReconcileNetworkLink func(context.Context, NetworkLinkTargetRequest) (NetworkLinkResponse, error)
type RemoveNetworkLink func(context.Context, NetworkLinkTargetRequest) (NetworkLinkResponse, error)

type CreateResolvedNetwork func(context.Context, network.CreationRequest) (domain.Network, error)
type DestroyResolvedNetwork func(context.Context, network.DestructionRequest) (domain.Network, error)
type ResolveNetworkTarget func(context.Context, string) (domain.Network, error)
type ListObservedNetworks func(context.Context) ([]network.Observation, error)
type InspectObservedNetwork func(context.Context, string) (network.Observation, error)
type ReconcileObservedNetworks func(context.Context) ([]network.Observation, error)
type ReconcileMachineNetworkAttachments func(context.Context, string) (domain.Machine, error)
type ExportResolvedNetwork func(context.Context, domain.Network) (network.ExportResult, error)
type CreateResolvedNetworkLink func(context.Context, domain.Network, string) (network.LinkResult, error)
type ListResolvedNetworkLinks func(context.Context) ([]network.LinkResult, error)
type ResolveNetworkLink func(context.Context, string) (network.LinkResult, error)

type NetworkService struct {
	Create    CreateNetwork
	List      ListNetworks
	Inspect   InspectNetwork
	Destroy   DestroyNetwork
	Export    ExportNetwork
	Unexport  UnexportNetwork
	Reconcile ReconcileNetworks
	Links     NetworkLinkService
}

type NetworkLinkService struct {
	Create    CreateNetworkLink
	List      ListNetworkLinks
	Inspect   InspectNetworkLink
	Reconcile ReconcileNetworkLink
	Remove    RemoveNetworkLink
}

type NetworkServiceConfig struct {
	VMDConfig             vmdconfig.VMDConfig
	CreateResolved        CreateResolvedNetwork
	DestroyResolved       DestroyResolvedNetwork
	Resolve               ResolveNetworkTarget
	ListObserved          ListObservedNetworks
	InspectObserved       InspectObservedNetwork
	ReconcileObserved     ReconcileObservedNetworks
	ReconcileMachine      ReconcileMachineNetworkAttachments
	ExportResolved        ExportResolvedNetwork
	UnexportResolved      ExportResolvedNetwork
	CreateLinkResolved    CreateResolvedNetworkLink
	ListLinksResolved     ListResolvedNetworkLinks
	InspectLinkResolved   ResolveNetworkLink
	ReconcileLinkResolved ResolveNetworkLink
	RemoveLinkResolved    ResolveNetworkLink
}

type CreateNetworkRequest struct {
	Name    string
	MTU     int
	Options domain.NetworkOptions
}

type ListNetworksRequest struct{}
type ReconcileNetworksRequest struct {
	Machine string
}

type NetworkTargetRequest struct {
	Target string
}

type CreateNetworkLinkRequest struct {
	Network   string
	Interface string
}

type ListNetworkLinksRequest struct{}

type NetworkLinkTargetRequest struct {
	Target string
}

type NetworkObservation struct {
	Network domain.Network            `json:"network"`
	Export  *domain.NetworkExport     `json:"export,omitempty"`
	Runtime domain.ExportRuntimeState `json:"runtime,omitempty"`
}

type NetworkResponse struct {
	Network domain.Network
}

type ListNetworksResponse struct {
	Observations []NetworkObservation
	Machine      *domain.Machine
}

type NetworkObservationResponse struct {
	Observation NetworkObservation
}

type NetworkExportResponse struct {
	Network  domain.Network
	Export   domain.NetworkExport
	Observed domain.ExportRuntimeState
}

type NetworkLinkObservation struct {
	Network  domain.Network
	Link     domain.NetworkLink
	Export   *domain.NetworkExport
	Observed domain.NetworkLinkRuntimeState
}

type NetworkLinkResponse struct {
	Observation NetworkLinkObservation
}

type ListNetworkLinksResponse struct {
	Observations []NetworkLinkObservation
}

func NewNetworkService(config NetworkServiceConfig) NetworkService {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	service := networkApplication{config: config}
	return NetworkService{
		Create: service.create, List: service.list, Inspect: service.inspect,
		Destroy: service.destroy, Export: service.export, Unexport: service.unexport,
		Reconcile: service.reconcile,
		Links: NetworkLinkService{Create: service.createLink, List: service.listLinks,
			Inspect: service.inspectLink, Reconcile: service.reconcileLink, Remove: service.removeLink},
	}
}

func (s networkApplication) createLink(ctx context.Context, request CreateNetworkLinkRequest) (NetworkLinkResponse, error) {
	if s.config.Resolve == nil || s.config.CreateLinkResolved == nil {
		return NetworkLinkResponse{}, unavailableNetworkOperation("link create")
	}
	resolved, err := s.config.Resolve(ctx, request.Network)
	if err != nil {
		return NetworkLinkResponse{}, err
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	result, err := s.config.CreateLinkResolved(opCtx, resolved, request.Interface)
	return NetworkLinkResponse{Observation: networkLinkObservation(result)}, err
}

func (s networkApplication) listLinks(ctx context.Context, _ ListNetworkLinksRequest) (ListNetworkLinksResponse, error) {
	if s.config.ListLinksResolved == nil {
		return ListNetworkLinksResponse{}, unavailableNetworkOperation("link list")
	}
	results, err := s.config.ListLinksResolved(ctx)
	observations := make([]NetworkLinkObservation, 0, len(results))
	for _, result := range results {
		observations = append(observations, networkLinkObservation(result))
	}
	return ListNetworkLinksResponse{Observations: observations}, err
}

func (s networkApplication) inspectLink(ctx context.Context, request NetworkLinkTargetRequest) (NetworkLinkResponse, error) {
	return s.resolveLink(ctx, request.Target, "link inspect", s.config.InspectLinkResolved)
}

func (s networkApplication) reconcileLink(ctx context.Context, request NetworkLinkTargetRequest) (NetworkLinkResponse, error) {
	return s.resolveLink(ctx, request.Target, "link reconcile", s.config.ReconcileLinkResolved)
}

func (s networkApplication) removeLink(ctx context.Context, request NetworkLinkTargetRequest) (NetworkLinkResponse, error) {
	return s.resolveLink(ctx, request.Target, "link remove", s.config.RemoveLinkResolved)
}

func (s networkApplication) resolveLink(ctx context.Context, target, operation string, resolve ResolveNetworkLink) (NetworkLinkResponse, error) {
	if resolve == nil {
		return NetworkLinkResponse{}, unavailableNetworkOperation(operation)
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	result, err := resolve(opCtx, target)
	return NetworkLinkResponse{Observation: networkLinkObservation(result)}, err
}

func networkLinkObservation(result network.LinkResult) NetworkLinkObservation {
	return NetworkLinkObservation{Network: result.Network, Link: result.Link, Export: result.Export, Observed: result.Observed}
}

type networkApplication struct {
	config NetworkServiceConfig
}

func (s networkApplication) create(ctx context.Context, request CreateNetworkRequest) (NetworkResponse, error) {
	if s.config.CreateResolved == nil {
		return NetworkResponse{}, unavailableNetworkOperation("create")
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	created, err := s.config.CreateResolved(opCtx, network.CreationRequest{Name: request.Name, MTU: request.MTU, Options: request.Options})
	return NetworkResponse{Network: created}, err
}

func (s networkApplication) list(ctx context.Context, _ ListNetworksRequest) (ListNetworksResponse, error) {
	if s.config.ListObserved == nil {
		return ListNetworksResponse{}, unavailableNetworkOperation("list")
	}
	observations, err := s.config.ListObserved(ctx)
	return ListNetworksResponse{Observations: networkObservations(observations)}, err
}

func (s networkApplication) inspect(ctx context.Context, request NetworkTargetRequest) (NetworkObservationResponse, error) {
	if s.config.InspectObserved == nil {
		return NetworkObservationResponse{}, unavailableNetworkOperation("inspect")
	}
	observation, err := s.config.InspectObserved(ctx, request.Target)
	return NetworkObservationResponse{Observation: networkObservation(observation)}, err
}

func (s networkApplication) destroy(ctx context.Context, request NetworkTargetRequest) (NetworkResponse, error) {
	if s.config.DestroyResolved == nil {
		return NetworkResponse{}, unavailableNetworkOperation("destroy")
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	destroyed, err := s.config.DestroyResolved(opCtx, network.DestructionRequest{Target: request.Target})
	return NetworkResponse{Network: destroyed}, err
}

func (s networkApplication) export(ctx context.Context, request NetworkTargetRequest) (NetworkExportResponse, error) {
	return s.changeExport(ctx, request.Target, "export", s.config.ExportResolved)
}

func (s networkApplication) unexport(ctx context.Context, request NetworkTargetRequest) (NetworkExportResponse, error) {
	return s.changeExport(ctx, request.Target, "unexport", s.config.UnexportResolved)
}

func (s networkApplication) changeExport(ctx context.Context, target, operation string, change ExportResolvedNetwork) (NetworkExportResponse, error) {
	if s.config.Resolve == nil || change == nil {
		return NetworkExportResponse{}, unavailableNetworkOperation(operation)
	}
	resolved, err := s.config.Resolve(ctx, target)
	if err != nil {
		return NetworkExportResponse{}, err
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	result, err := change(opCtx, resolved)
	if err != nil {
		return NetworkExportResponse{Network: resolved}, err
	}
	return NetworkExportResponse{Network: result.Network, Export: result.Export, Observed: result.Observed}, err
}

func (s networkApplication) reconcile(ctx context.Context, request ReconcileNetworksRequest) (ListNetworksResponse, error) {
	if request.Machine != "" {
		if s.config.ReconcileMachine == nil {
			return ListNetworksResponse{}, unavailableNetworkOperation("machine attachment reconcile")
		}
		opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
		defer cancel()
		machine, err := s.config.ReconcileMachine(opCtx, request.Machine)
		return ListNetworksResponse{Machine: &machine}, err
	}
	if s.config.ReconcileObserved == nil {
		return ListNetworksResponse{}, unavailableNetworkOperation("reconcile")
	}
	observations, err := s.config.ReconcileObserved(ctx)
	return ListNetworksResponse{Observations: networkObservations(observations)}, err
}

func networkObservations(values []network.Observation) []NetworkObservation {
	result := make([]NetworkObservation, 0, len(values))
	for _, value := range values {
		result = append(result, networkObservation(value))
	}
	return result
}

func networkObservation(value network.Observation) NetworkObservation {
	return NetworkObservation{Network: value.Network, Export: value.Export, Runtime: value.Runtime}
}

func unavailableNetworkOperation(operation string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network operation is unavailable", Fields: []diagnostic.Field{{Label: "operation", Value: operation}}}
}
