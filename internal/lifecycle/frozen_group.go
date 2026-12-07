// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"slices"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// WithFrozenMachines holds every machine claim until capture finishes. It
// never resumes completed freezes when a later machine or capture fails.
func (s MachineService) WithFrozenMachines(ctx context.Context, ids []string, capture func([]domain.Machine) error) (resultErr error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, id := range ids {
		release, err := s.store.ClaimMachineOperation(ctx, id)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, release()) }()
	}
	machines := make([]domain.Machine, 0, len(ids))
	for _, id := range ids {
		m, err := s.store.Resolve(ctx, id)
		if err != nil {
			return err
		}
		if m.BootIntent != nil || m.Runtime == nil || (m.State != domain.MachineRunning && m.State != domain.MachineFrozen) {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack checkpoint requires running or frozen machines without pending boot operations", Fields: []diagnostic.Field{{Label: "machine", Value: m.Name}}}
		}
		machines = append(machines, m)
	}
	for i, m := range machines {
		if m.State == domain.MachineRunning {
			frozen, err := s.freeze(ctx, m.ID)
			if err != nil {
				return err
			}
			machines[i] = frozen
		}
	}
	return capture(machines)
}

// RestoreFrozen loads a checkpoint without running any guest instructions.
func (s MachineService) RestoreFrozen(ctx context.Context, target, execution, accelerator string) error {
	_, err := withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Machine, error) {
		policy, err := acceleration.Parse(accelerator)
		if err != nil {
			return domain.Machine{}, err
		}
		change, err := s.transitions.prepareStart(ctx, id, backend.StartOptions{RestoreExecution: execution, LeavePaused: true, Accelerator: policy})
		if err != nil {
			return domain.Machine{}, err
		}
		return s.transitions.execute(ctx, change)
	})
	return err
}

type heldMachineClaimsKey struct{}

func machineClaimHeld(ctx context.Context, id string) bool {
	held, _ := ctx.Value(heldMachineClaimsKey{}).(map[string]bool)
	return held[id]
}

// WithMachineClaims holds a group through registration, paused loading and
// resume. Only this package can mint the context proof used for nested calls.
func (s MachineService) WithMachineClaims(ctx context.Context, ids []string, action func(context.Context) error) (resultErr error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	held := make(map[string]bool, len(ids))
	for _, id := range ids {
		release, err := s.store.ClaimMachineOperation(ctx, id)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, release()) }()
		held[id] = true
	}
	return action(context.WithValue(ctx, heldMachineClaimsKey{}, held))
}
