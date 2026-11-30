// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"net/netip"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/network"
)

type AttachMachineNetwork func(context.Context, AttachMachineNetworkRequest) (MachineResponse, error)
type DetachMachineNetwork func(context.Context, DetachMachineNetworkRequest) (MachineResponse, error)

type AttachResolvedMachineNetwork func(context.Context, string, domain.MachineNIC) (domain.Machine, error)
type DetachResolvedMachineNetwork func(context.Context, string, string) (domain.Machine, error)

type AttachMachineNetworkRequest struct {
	Network string
	Target  string
	IP      string
	MAC     string
}

type DetachMachineNetworkRequest struct {
	Network string
	Target  string
}

func (s machineApplication) attachNetwork(ctx context.Context, request AttachMachineNetworkRequest) (MachineResponse, error) {
	resolvedNetwork, machine, err := s.resolveNetworkAndMachine(ctx, request.Network, request.Target)
	if err != nil {
		return MachineResponse{}, err
	}
	nic := domain.MachineNIC{
		NetworkID: resolvedNetwork.ID, NetworkName: resolvedNetwork.Name,
		MAC: network.MACForAttachment(machine.ID, resolvedNetwork.ID),
	}
	for _, existing := range machine.NICs {
		if existing.NetworkID == resolvedNetwork.ID {
			nic.MAC = existing.MAC
			break
		}
	}
	if request.IP != "" {
		prefix, parseErr := netip.ParsePrefix(request.IP)
		if parseErr != nil {
			return MachineResponse{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "IP address is invalid",
				Fields: []diagnostic.Field{{Label: "option", Value: "--ip"}, {Label: "received value", Value: request.IP}, {Label: "expected format", Value: "CIDR notation, such as 10.80.0.12/24"}}, Cause: parseErr,
			}
		}
		nic.IP = prefix.String()
	}
	if request.MAC != "" {
		nic.MAC, err = requestedMAC(request.MAC, machine.ID)
		if err != nil {
			return MachineResponse{}, err
		}
	}
	if s.config.AttachNetworkResolved == nil {
		return MachineResponse{}, unavailableMachineOperation("attach network")
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	updated, err := s.config.AttachNetworkResolved(opCtx, machine.ID, nic)
	if err != nil {
		return MachineResponse{}, err
	}
	return MachineResponse{Machine: updated}, nil
}

func (s machineApplication) detachNetwork(ctx context.Context, request DetachMachineNetworkRequest) (MachineResponse, error) {
	if s.config.ResolveNetwork == nil || s.config.DetachNetworkResolved == nil {
		return MachineResponse{}, unavailableMachineOperation("detach network")
	}
	resolvedNetwork, err := s.config.ResolveNetwork(ctx, request.Network)
	if err != nil {
		return MachineResponse{}, err
	}
	opCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.NetworkOperationTimeout)
	defer cancel()
	updated, err := s.config.DetachNetworkResolved(opCtx, request.Target, resolvedNetwork.ID)
	if err != nil {
		return MachineResponse{}, err
	}
	return MachineResponse{Machine: updated}, nil
}

func (s machineApplication) resolveNetworkAndMachine(ctx context.Context, networkTarget, machineTarget string) (domain.Network, domain.Machine, error) {
	if s.config.ResolveNetwork == nil || s.config.ResolveMachine == nil {
		return domain.Network{}, domain.Machine{}, unavailableMachineOperation("resolve network attachment")
	}
	resolvedNetwork, err := s.config.ResolveNetwork(ctx, networkTarget)
	if err != nil {
		return domain.Network{}, domain.Machine{}, err
	}
	machine, err := s.config.ResolveMachine(ctx, machineTarget)
	if err != nil {
		return domain.Network{}, domain.Machine{}, err
	}
	return resolvedNetwork, machine, nil
}
