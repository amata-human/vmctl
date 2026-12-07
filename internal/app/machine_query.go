// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
)

type WaitMachine func(ctx context.Context, target, observed, operation string) (domain.MachineWaitResult, error)

type InspectMachine func(context.Context, MachineTargetRequest) (MachineResponse, error)
type PublishMachinePort func(context.Context, PublishMachinePortRequest) (MachinePublicationResponse, error)
type UnpublishMachinePort func(context.Context, UnpublishMachinePortRequest) (MachinePublicationResponse, error)
type ListMachinePublications func(context.Context, ListMachinePublicationsRequest) (ListMachinePublicationsResponse, error)

type ResolveMachine func(context.Context, string) (domain.Machine, error)
type PublishResolvedMachinePort func(context.Context, string, domain.PortPublication) (lifecycle.PublicationResult, error)
type UnpublishResolvedMachinePort func(context.Context, domain.PublicationEndpoint) (lifecycle.PublicationResult, error)
type ListResolvedMachinePublications func(context.Context, string) ([]lifecycle.PublicationResult, error)

type PublishMachinePortRequest struct {
	Target      string
	Publication domain.PortPublication
}

type UnpublishMachinePortRequest struct {
	Endpoint domain.PublicationEndpoint
}

type ListMachinePublicationsRequest struct {
	Target string
}

type MachinePublication struct {
	Machine     domain.Machine
	Publication domain.PortPublication
}

type MachinePublicationResponse struct {
	Result MachinePublication
}

type ListMachinePublicationsResponse struct {
	Results []MachinePublication
}

func (s machineApplication) inspect(ctx context.Context, request MachineTargetRequest) (MachineResponse, error) {
	if s.config.ResolveMachine == nil {
		return MachineResponse{}, unavailableMachineOperation("inspect")
	}
	machine, err := s.config.ResolveMachine(ctx, request.Target)
	if err != nil {
		return MachineResponse{}, err
	}
	if s.config.ActiveMachineDone != nil {
		if done := s.config.ActiveMachineDone(machine.ID); done != nil {
			timer := time.NewTimer(s.config.VMDConfig.ReconciliationTimeout)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return MachineResponse{}, ctx.Err()
			case <-timer.C:
				return MachineResponse{}, &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "timed out waiting for machine reconciliation", Fields: []diagnostic.Field{{Label: "machine", Value: machine.ID}}, Hint: "use vm inspect --no-wait to read the last committed snapshot", Cause: context.DeadlineExceeded}
			case <-done:
				return s.inspectExact(ctx, MachineTargetRequest{Target: machine.ID})
			}
		}
	}
	return MachineResponse{Machine: machine}, nil
}

func (s machineApplication) inspectExact(ctx context.Context, request MachineTargetRequest) (MachineResponse, error) {
	if s.config.ResolveMachine == nil {
		return MachineResponse{}, unavailableMachineOperation("inspect")
	}
	machine, err := s.config.ResolveMachine(ctx, request.Target)
	if err != nil {
		return MachineResponse{}, err
	}
	return MachineResponse{Machine: machine}, nil
}

func (s machineApplication) publish(ctx context.Context, request PublishMachinePortRequest) (MachinePublicationResponse, error) {
	if s.config.PublishResolved == nil {
		return MachinePublicationResponse{}, unavailableMachineOperation("publish")
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.PublicationTimeout)
	defer cancel()
	result, err := s.config.PublishResolved(opCtx, request.Target, request.Publication)
	if err != nil {
		return MachinePublicationResponse{}, err
	}
	return MachinePublicationResponse{Result: machinePublication(result)}, nil
}

func (s machineApplication) unpublish(ctx context.Context, request UnpublishMachinePortRequest) (MachinePublicationResponse, error) {
	if s.config.UnpublishResolved == nil {
		return MachinePublicationResponse{}, unavailableMachineOperation("unpublish")
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.PublicationTimeout)
	defer cancel()
	result, err := s.config.UnpublishResolved(opCtx, request.Endpoint)
	if err != nil {
		return MachinePublicationResponse{}, err
	}
	return MachinePublicationResponse{Result: machinePublication(result)}, nil
}

func (s machineApplication) listPublications(ctx context.Context, request ListMachinePublicationsRequest) (ListMachinePublicationsResponse, error) {
	if s.config.ListPublicationsResolved == nil {
		return ListMachinePublicationsResponse{}, unavailableMachineOperation("list publications")
	}
	results, err := s.config.ListPublicationsResolved(ctx, request.Target)
	if err != nil {
		return ListMachinePublicationsResponse{}, err
	}
	response := ListMachinePublicationsResponse{Results: make([]MachinePublication, 0, len(results))}
	for _, result := range results {
		response.Results = append(response.Results, machinePublication(result))
	}
	return response, nil
}

func machinePublication(result lifecycle.PublicationResult) MachinePublication {
	return MachinePublication{Machine: result.Machine, Publication: result.Publication}
}
