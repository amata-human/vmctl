// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// Stop validates the selected stack machines, then stops the running machines
// in reverse dependency order.
func (s StackService) Stop(ctx context.Context, config Config, selected []string) (_ Result, returnErr error) {
	if err := config.RequireRuntimeSupport("stop"); err != nil {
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
	selectedMachines, err := s.ResolveStopMachines(ctx, config, selected)
	if err != nil {
		return Result{}, err
	}
	var machines []domain.Machine
	for _, machine := range selectedMachines {
		if machine.State == domain.MachineStopped && machine.Runtime != nil {
			return Result{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack machine runtime recovery is required", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: machine.Runtime.Generation}}, Hint: "inspect the machine runtime or use stack down with force"}
		}
		if machine.State != domain.MachineStopped {
			machines = append(machines, machine)
		}
	}

	if s.Runtime == nil {
		return Result{}, invalidStackOperation("stack runtime is unavailable")
	}
	if err := s.Store.SetStackDeviceLifecycle(ctx, config.Name, false); err != nil {
		return Result{}, err
	}
	result := Result{}
	for _, machine := range machines {
		stopped, err := s.Runtime.StopMachine(ctx, machine.ID)
		if err != nil {
			return result, err
		}
		result.ResourceIDs = append(result.ResourceIDs, stopped.ID)
	}
	return result, nil
}

// ResolveStopMachines identifies the existing machines selected by Stop without
// requiring their runtime state to be settled. Stop repeats this validation
// under its stack claim after request reconciliation.
func (s StackService) ResolveStopMachines(ctx context.Context, config Config, selected []string) ([]domain.Machine, error) {
	if s.Store == nil {
		return nil, invalidStackOperation("stack store is unavailable")
	}
	wanted := make(map[string]bool, len(selected))
	for _, name := range selected {
		if _, ok := config.VMs[name]; !ok {
			return nil, stackMachineNotFound(config.Name, name)
		}
		wanted[name] = true
	}
	order, err := config.VMOrder()
	if err != nil {
		return nil, err
	}

	machines := make([]domain.Machine, 0, len(order))
	for index := len(order) - 1; index >= 0; index-- {
		name := order[index]
		if len(wanted) != 0 && !wanted[name] {
			continue
		}
		machine, err := s.Store.Resolve(ctx, name)
		if errors.Is(err, identifier.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if machine.Stack != config.Name {
			return nil, machineOwnershipError(name, config.Name, machine.Stack)
		}
		machines = append(machines, machine)
	}
	return machines, nil
}
