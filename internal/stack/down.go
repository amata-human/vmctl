// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"sort"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// Down validates stack ownership and network dependencies, then stops and
// destroys owned machines before deleting owned networks.
func (s StackService) Down(ctx context.Context, config Config, options DownOptions) (_ Result, returnErr error) {
	if err := config.RequireRuntimeSupport("down"); err != nil {
		return Result{}, err
	}
	if s.Store == nil {
		return Result{}, invalidStackOperation("stack store is unavailable")
	}
	release, err := s.Store.ClaimStackOperation(ctx, config.Name)
	if err != nil {
		return Result{}, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if err := s.Store.SetStackDeviceLifecycle(ctx, config.Name, false); err != nil {
		return Result{}, err
	}
	pending, err := s.Store.StackTeardown(ctx, config.Name)
	if err == nil {
		if options.Force && !pending.Force {
			pending.Force = true
			if err := s.Store.BeginStackTeardown(ctx, pending); err != nil {
				return Result{}, err
			}
		}
		return s.resumeTeardown(ctx, pending)
	}
	if !errors.Is(err, identifier.ErrNotFound) {
		return Result{}, err
	}
	machines, err := s.Store.List(ctx)
	if err != nil {
		return Result{}, err
	}
	networks, err := s.Store.ListNetworks(ctx)
	if err != nil {
		return Result{}, err
	}
	volumes, err := s.Store.ListVolumes(ctx)
	if err != nil {
		return Result{}, err
	}
	links, err := s.Store.ListNetworkLinks(ctx)
	if err != nil {
		return Result{}, err
	}

	allOwnedMachines := make(map[string]domain.Machine)
	for _, machine := range machines {
		if machine.Stack == config.Name {
			allOwnedMachines[machine.Name] = machine
		}
	}
	allOwnedNetworks := make(map[string]domain.Network)
	for _, network := range networks {
		if network.Stack == config.Name {
			allOwnedNetworks[network.Name] = network
		}
	}
	var ownedVolumes []domain.Volume
	if options.RemoveVolumes {
		for _, volume := range volumes {
			if volume.Stack == config.Name {
				ownedVolumes = append(ownedVolumes, volume)
			}
		}
		sort.Slice(ownedVolumes, func(i, j int) bool { return ownedVolumes[i].Name > ownedVolumes[j].Name })
	}

	machineScope := make(map[string]struct{}, len(config.VMs)+len(allOwnedMachines))
	for name := range config.VMs {
		machineScope[name] = struct{}{}
	}
	networkScope := make(map[string]struct{}, len(config.Networks)+len(allOwnedNetworks))
	for localName, network := range config.Networks {
		if !network.External {
			networkScope[NetworkName(localName, network)] = struct{}{}
		}
	}
	if options.RemoveOrphans {
		for name := range allOwnedMachines {
			machineScope[name] = struct{}{}
		}
		for name := range allOwnedNetworks {
			networkScope[name] = struct{}{}
		}
	}

	ownedMachines := make(map[string]domain.Machine, len(allOwnedMachines))
	var orphanMachines []string
	for name, machine := range allOwnedMachines {
		if _, selected := machineScope[name]; selected {
			ownedMachines[name] = machine
		} else {
			orphanMachines = append(orphanMachines, name)
		}
	}
	ownedNetworks := make(map[string]domain.Network, len(allOwnedNetworks))
	var orphanNetworks []string
	for name, network := range allOwnedNetworks {
		if _, selected := networkScope[name]; selected {
			ownedNetworks[name] = network
		} else {
			orphanNetworks = append(orphanNetworks, name)
		}
	}
	sort.Strings(orphanMachines)
	sort.Strings(orphanNetworks)
	linksByNetwork := make(map[string]domain.NetworkLink, len(links))
	for _, link := range links {
		linksByNetwork[link.NetworkID] = link
	}
	for _, network := range ownedNetworks {
		link, exists := linksByNetwork[network.ID]
		if !exists {
			continue
		}
		if link.OwnerStack != config.Name {
			owner := link.OwnerStack
			if owner == "" {
				owner = "imperative"
			}
			return Result{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack network has a link owned by another workflow", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "link owner", Value: owner}}, Hint: "remove the link with its owning workflow before retrying stack down"}
		}
	}

	if err := s.validateNetworkDependencies(ctx, ownedMachines, ownedNetworks, machines, config.Name, options.RemoveOrphans); err != nil {
		return Result{}, err
	}
	orderedMachines, err := orderedOwnedMachines(config, ownedMachines, options.machineOrder)
	if err != nil {
		return Result{}, err
	}
	networkNames := SortedKeys(ownedNetworks)
	sort.Sort(sort.Reverse(sort.StringSlice(networkNames)))

	if s.Runtime == nil {
		return Result{}, invalidStackOperation("stack runtime is unavailable")
	}
	plan := domain.StackTeardown{Stack: config.Name, Source: options.Source, RegisteredStack: options.RegisteredStack, Force: options.Force}
	if plan.Source == "" {
		plan.Source = config.Source
	}
	for _, machine := range orderedMachines {
		plan.Machines = append(plan.Machines, machine.ID)
	}
	for _, name := range networkNames {
		plan.Networks = append(plan.Networks, ownedNetworks[name].ID)
	}
	for _, volume := range ownedVolumes {
		plan.Volumes = append(plan.Volumes, volume.ID)
	}
	if len(orphanMachines) == 0 {
		devices, err := s.Store.ListDevices(ctx)
		if err != nil {
			return Result{}, err
		}
		for _, device := range devices {
			if device.Stack == config.Name {
				plan.Devices = append(plan.Devices, device.ID)
			}
		}
	}
	if len(plan.Devices) != 0 && s.RemoveDevice == nil {
		return Result{}, invalidStackOperation("device cleanup is unavailable")
	}
	if err := s.Store.BeginStackTeardown(ctx, plan); err != nil {
		return Result{}, err
	}
	return s.resumeTeardown(ctx, plan)
}
