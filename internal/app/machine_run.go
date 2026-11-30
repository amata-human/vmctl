// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/probe"
	"github.com/NVIDIA/vmctl/internal/vsock"
)

type RunMachine func(context.Context, RunMachineRequest) (MachineResponse, error)

type RunMachineRequest struct {
	Name             string
	Image            string
	Architecture     string
	CPUs             int
	MemoryMiB        int
	AllowEgress      bool
	Networks         []string
	NetworkIPs       []MachineNetworkValue
	NetworkMACs      []MachineNetworkValue
	Publications     []domain.PortPublication
	ProbeOverride    *domain.ProbeOverride
	WaitReady        bool
	ReadinessTimeout time.Duration
}

func (s machineApplication) run(ctx context.Context, request RunMachineRequest) (MachineResponse, error) {
	if request.WaitReady && request.ReadinessTimeout <= 0 {
		return MachineResponse{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "readiness timeout must be positive",
			Fields: []diagnostic.Field{{Label: "received value", Value: request.ReadinessTimeout.String()}, {Label: "expected", Value: "a duration greater than zero"}},
		}
	}
	if s.config.ResolveImage == nil {
		return MachineResponse{}, unavailableMachineCreate("image resolver is unavailable")
	}
	image, err := s.config.ResolveImage(ctx, request.Image)
	if err != nil {
		return MachineResponse{}, err
	}
	effectiveProbes := probe.Resolve(image.Probes, request.ProbeOverride)
	if request.WaitReady && effectiveProbes != nil && effectiveProbes.Readiness != nil && s.config.WaitReady == nil {
		return MachineResponse{}, unavailableMachineOperation("wait for readiness")
	}
	if request.WaitReady && !s.config.AllowReadinessWithoutProbe && (effectiveProbes == nil || effectiveProbes.Readiness == nil) {
		return MachineResponse{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine cannot wait for a disabled readiness probe",
			Fields: []diagnostic.Field{{Label: "machine", Value: request.Name}, {Label: "image", Value: image.Tag}},
			Hint:   "enable the readiness probe or omit '--wait-ready'",
		}
	}
	newID := s.config.NewID
	if newID == nil {
		newID = identifier.New
	}
	id, err := newID()
	if err != nil {
		return MachineResponse{}, err
	}
	opCtx, cancelOperation := context.WithTimeout(ctx, s.config.VMDConfig.ActionTimeout)
	nics, err := s.resolveNICs(opCtx, id, CreateMachineRequest{
		Name: request.Name, Networks: request.Networks,
		NetworkIPs: request.NetworkIPs, NetworkMACs: request.NetworkMACs,
	})
	if err != nil {
		cancelOperation()
		return MachineResponse{}, err
	}
	resolved, err := machinespec.Resolve(machinespec.Input{
		ID: id, Name: request.Name, Source: machinespec.SourceCommand, VsockCID: vsock.CIDForID(id),
		HostArchitecture: s.config.HostArchitecture,
		Image:            &image, ImageSource: machinespec.SourceCommand,
		NICs: nics, Publications: request.Publications,
		Overrides: machinespec.Overrides{
			Arch: request.Architecture, CPUs: request.CPUs, MemoryMiB: request.MemoryMiB,
			AllowEgress: request.AllowEgress, ProbeOverride: request.ProbeOverride, Source: machinespec.SourceCommand,
		},
	})
	if err != nil {
		cancelOperation()
		return MachineResponse{}, err
	}
	managedKey, managed, err := managedSSHPublicKey(ctx, s.config.ManagedSSHPublicKey)
	if err != nil {
		cancelOperation()
		return MachineResponse{}, err
	}
	if managed {
		if err := applyManagedSSHPublicKey(&resolved, managedKey); err != nil {
			cancelOperation()
			return MachineResponse{}, err
		}
	}
	if s.config.CreateResolved == nil {
		cancelOperation()
		return MachineResponse{}, unavailableMachineCreate("machine mutation service is unavailable")
	}
	now := s.config.Now
	if now == nil {
		now = time.Now
	}
	machine := machineFromResolvedSpec(resolved, now().UTC())
	running, err := s.config.CreateResolved(opCtx, lifecycle.CreationRequest{
		Machine: machine, Image: &image, Start: true,
		StartOptions: backend.StartOptions{WaitForCloudInit: request.WaitReady},
	})
	cancelOperation()
	if err != nil {
		return MachineResponse{}, err
	}
	if !request.WaitReady {
		return MachineResponse{Machine: running}, nil
	}
	if s.config.Emit != nil {
		if err := s.config.Emit(ctx, Event{Kind: EventMachineWaiting, Machine: running.Name}); err != nil {
			return MachineResponse{}, err
		}
	}
	readyCtx, cancelReady := context.WithTimeout(ctx, request.ReadinessTimeout)
	defer cancelReady()
	if err := s.config.WaitReady(readyCtx, ctx, running); err != nil {
		return MachineResponse{}, err
	}
	return MachineResponse{Machine: running}, nil
}
