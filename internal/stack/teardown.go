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

// Reconcile resumes committed teardown plans without opening a stack manifest.
// Each worker owns the same process claim as an explicit retry.
func (s StackService) Reconcile(ctx context.Context) error {
	plans, err := s.Store.ListStackTeardowns(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := s.ReconcileStack(ctx, plan.Stack); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// ReconcileStack resumes a committed teardown for one stack.
func (s StackService) ReconcileStack(ctx context.Context, name string) (returnErr error) {
	release, err := s.Store.ClaimStackOperation(ctx, name)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	plan, err := s.Store.StackTeardown(ctx, name)
	if errors.Is(err, identifier.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.resumeTeardown(ctx, plan)
	return err
}

func (s StackService) resumeTeardown(ctx context.Context, plan domain.StackTeardown) (Result, error) {
	result := Result{}
	if s.Runtime == nil {
		return result, invalidStackOperation("stack runtime is unavailable")
	}
	if len(plan.Devices) != 0 && s.RemoveDevice == nil {
		return result, invalidStackOperation("device cleanup is unavailable")
	}
	options := DownOptions{Force: plan.Force, Source: plan.Source, RegisteredStack: plan.RegisteredStack}
	var machines []domain.Machine
	for _, id := range plan.Machines {
		machine, err := s.Store.Resolve(ctx, id)
		if errors.Is(err, identifier.ErrNotFound) {
			continue
		}
		if err != nil {
			return result, err
		}
		if machine.ID != id || machine.Stack != plan.Stack {
			return result, staleStack("machine", id, "teardown ownership changed")
		}
		machines = append(machines, machine)
		if machine.State == domain.MachineStopped && machine.Runtime == nil && !plan.Force {
			continue
		}
		if machine.State == domain.MachineStopped && !plan.Force {
			return result, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack machine runtime recovery is required", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: machine.Runtime.Generation}}, Hint: "retry stack down with force to terminate the unresolved runtime"}
		}
		var stopped domain.Machine
		if plan.Force {
			stopped, err = s.Runtime.KillMachine(ctx, id)
		} else {
			stopped, err = s.Runtime.StopMachine(ctx, id)
		}
		if err != nil {
			return result, err
		}
		result.ResourceIDs = append(result.ResourceIDs, stopped.ID)
	}
	for _, machine := range machines {
		destroyed, err := s.Runtime.DestroyMachine(ctx, machine.ID)
		if err != nil {
			return result, err
		}
		result.ResourceIDs = append(result.ResourceIDs, destroyed.ID)
	}
	for _, id := range plan.Devices {
		if err := s.RemoveDevice(ctx, id); err != nil {
			return result, err
		}
	}
	for _, id := range plan.Volumes {
		volume, err := s.Store.ResolveVolume(ctx, id)
		if errors.Is(err, identifier.ErrNotFound) {
			continue
		}
		if err != nil {
			return result, err
		}
		if volume.ID != id || volume.Stack != plan.Stack {
			return result, staleStack("volume", id, "teardown ownership changed")
		}
		destroyed, err := s.Runtime.DestroyVolume(ctx, id)
		if err != nil {
			return result, err
		}
		result.ResourceIDs = append(result.ResourceIDs, destroyed.ID)
	}
	// A network service removes its catalog row before touching the namespace.
	// Restore only the exact durable snapshot before retrying that cleanup.
	for _, network := range plan.NetworkCleanups {
		if _, err := s.Store.ResolveNetwork(ctx, network.ID); errors.Is(err, identifier.ErrNotFound) {
			if err := s.Store.AddNetwork(ctx, network); err != nil {
				return result, err
			}
		} else if err != nil {
			return result, err
		}
	}
	var networks []domain.Network
	for _, id := range plan.Networks {
		network, err := s.Store.ResolveNetwork(ctx, id)
		if errors.Is(err, identifier.ErrNotFound) {
			continue
		}
		if err != nil {
			return result, err
		}
		if network.ID != id || network.Stack != plan.Stack {
			return result, staleStack("network", id, "teardown ownership changed")
		}
		networks = append(networks, network)
		link, err := s.Store.NetworkLink(ctx, id)
		if errors.Is(err, identifier.ErrNotFound) {
			continue
		}
		if err != nil {
			return result, err
		}
		if err := s.Runtime.RemoveNetworkLink(ctx, network, plan.Stack, options); err != nil {
			return result, err
		}
		result.ResourceIDs = append(result.ResourceIDs, link.ID)
	}
	for _, network := range networks {
		if err := s.Runtime.DestroyNetwork(ctx, network, options); err != nil {
			return result, err
		}
		if err := s.Store.CompleteStackNetworkRemoval(ctx, plan.Stack, network.ID); err != nil {
			return result, err
		}
		result.ResourceIDs = append(result.ResourceIDs, network.ID)
	}
	if err := s.Store.FinishStackTeardown(ctx, plan.Stack); err != nil {
		return result, err
	}
	// Report retained orphans from current state, including children that
	// appeared between initial preflight and the durable teardown fence.
	remainingMachines, err := s.Store.List(ctx)
	if err != nil {
		return result, err
	}
	for _, machine := range remainingMachines {
		if machine.Stack == plan.Stack {
			result.OrphanMachines = append(result.OrphanMachines, machine.Name)
		}
	}
	remainingNetworks, err := s.Store.ListNetworks(ctx)
	if err != nil {
		return result, err
	}
	for _, network := range remainingNetworks {
		if network.Stack == plan.Stack {
			result.OrphanNetworks = append(result.OrphanNetworks, network.Name)
		}
	}
	sort.Strings(result.OrphanMachines)
	sort.Strings(result.OrphanNetworks)
	return result, nil
}
