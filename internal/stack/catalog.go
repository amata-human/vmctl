// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"sort"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// Deployment combines durable stack registration metadata with the resources
// that currently carry the stack's ownership marker. Registered is false for
// stacks discovered from state written before stack registration was added.
type Deployment struct {
	Registration domain.StackRegistration `json:"registration"`
	Registered   bool                     `json:"registered"`
	Machines     []domain.Machine         `json:"machines"`
	Networks     []domain.Network         `json:"networks"`
	Volumes      []domain.Volume          `json:"volumes"`
	Devices      []domain.VirtualDevice   `json:"devices,omitempty"`
	Teardown     *domain.StackTeardown    `json:"teardown,omitempty"`
}

func (s StackService) ListDeployments(ctx context.Context) ([]Deployment, error) {
	if s.Store == nil {
		return nil, invalidStackOperation("stack store is unavailable")
	}
	registrations, err := s.Store.ListStackRegistrations(ctx)
	if err != nil {
		return nil, err
	}
	machines, err := s.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	networks, err := s.Store.ListNetworks(ctx)
	if err != nil {
		return nil, err
	}
	volumes, err := s.Store.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	devices, err := s.Store.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	plans, err := s.Store.ListStackTeardowns(ctx)
	if err != nil {
		return nil, err
	}

	byName := make(map[string]*Deployment)
	ensure := func(name string) *Deployment {
		deployment := byName[name]
		if deployment == nil {
			deployment = &Deployment{Registration: domain.StackRegistration{Name: name}}
			byName[name] = deployment
		}
		return deployment
	}
	for _, registration := range registrations {
		deployment := ensure(registration.Name)
		deployment.Registration = registration
		deployment.Registered = true
	}
	for _, device := range devices {
		deployment := ensure(device.Stack)
		deployment.Devices = append(deployment.Devices, device)
	}
	for _, plan := range plans {
		deployment := ensure(plan.Stack)
		deployment.Teardown = &plan
	}
	for _, machine := range machines {
		if machine.Stack != "" {
			deployment := ensure(machine.Stack)
			deployment.Machines = append(deployment.Machines, machine)
		}
	}
	for _, network := range networks {
		if network.Stack != "" {
			deployment := ensure(network.Stack)
			deployment.Networks = append(deployment.Networks, network)
		}
	}
	for _, volume := range volumes {
		if volume.Stack != "" {
			deployment := ensure(volume.Stack)
			deployment.Volumes = append(deployment.Volumes, volume)
		}
	}

	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]Deployment, 0, len(names))
	for _, name := range names {
		deployment := byName[name]
		sort.Slice(deployment.Machines, func(i, j int) bool { return deployment.Machines[i].Name < deployment.Machines[j].Name })
		sort.Slice(deployment.Networks, func(i, j int) bool { return deployment.Networks[i].Name < deployment.Networks[j].Name })
		sort.Slice(deployment.Volumes, func(i, j int) bool { return deployment.Volumes[i].Name < deployment.Volumes[j].Name })
		result = append(result, *deployment)
	}
	return result, nil
}

func (s StackService) InspectDeployment(ctx context.Context, name string) (Deployment, error) {
	deployments, err := s.ListDeployments(ctx)
	if err != nil {
		return Deployment{}, err
	}
	for _, deployment := range deployments {
		if deployment.Registration.Name == name {
			return deployment, nil
		}
	}
	return Deployment{}, &diagnostic.Error{
		Code: diagnostic.CodeNotFound, Summary: "stack was not found",
		Fields: []diagnostic.Field{{Label: "stack", Value: name}},
		Hint:   "run 'vm stack list' to see registered and discovered stacks",
		Cause:  identifier.ErrNotFound,
	}
}

// DownRegistered destroys every resource carrying the named stack's ownership
// marker. It does not reopen the recorded manifest, so stale and missing paths
// cannot prevent teardown.
func (s StackService) DownRegistered(ctx context.Context, name string, options DownOptions) (Result, error) {
	deployment, err := s.InspectDeployment(ctx, name)
	if err != nil {
		return Result{}, err
	}
	options.RemoveOrphans = true
	options.RegisteredStack = name
	options.Source = deployment.Registration.Source
	options.machineOrder = append([]string(nil), deployment.Registration.MachineOrder...)
	return s.Down(ctx, Config{Name: name}, options)
}
