// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
)

// isRecoveryCancellation excludes combined failures so yielding to a force
// owner cannot hide a failed claim release, cleanup or state finalization.
func isRecoveryCancellation(err error) bool {
	for err != nil {
		if structured, ok := err.(*diagnostic.Error); ok && len(structured.Related) != 0 {
			return false
		}
		if _, combined := err.(interface{ Unwrap() []error }); combined {
			return false
		}
		if err == context.Canceled {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}

func (s MachineService) withMachineControl(ctx context.Context, target string, force bool, operation func(context.Context, string) (domain.Machine, error)) (domain.Machine, error) {
	return s.withMachineControlContext(ctx, target, force, func(ctx context.Context, machineID string) (domain.Machine, error) {
		coordinator, coordinated := s.store.(machineControlContextStore)
		machine, err := withMachineOperationClaim(ctx, s.store, machineID, func(machineID string) (domain.Machine, error) {
			machine, err := operation(ctx, machineID)
			if coordinated && (err == nil || !errors.Is(context.Cause(ctx), invocation.ErrClientDisconnected)) {
				coordinator.MachineControlClaimed(ctx)
			}
			return machine, err
		})
		return machine, err
	})
}

func (s MachineService) withMachineControlContext(ctx context.Context, target string, force bool, operation func(context.Context, string) (domain.Machine, error)) (domain.Machine, error) {
	if s.store == nil {
		return operation(ctx, target)
	}
	machine, err := s.store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	if coordinator, ok := s.store.(machineControlContextStore); ok {
		controlCtx, done, err := coordinator.MachineControlContext(ctx, machine.ID, force)
		if err != nil {
			return domain.Machine{}, err
		}
		defer done()
		ctx = controlCtx
	}
	return operation(ctx, machine.ID)
}

// clearRestartIntent runs while the machine claim is held. Runtime locators
// remain available for exact cleanup of a replacement. Only an explicitly
// accepted stop/delete or supersession calls this cancellation boundary.
func (s MachineService) clearRestartIntent(ctx context.Context, machineID string, relinquishShutdown bool) (domain.Machine, error) {
	return s.transitions.Store.Update(ctx, machineID, func(current *domain.Machine) error {
		if !relinquishShutdown {
			current.DesiredState = domain.MachineStopped
		}
		return applyBoot(current, bootEvent{Kind: bootIntentCancelled, RelinquishShutdown: relinquishShutdown})
	})
}

// relinquishShutdown records an unfreeze already performed by this operation
// and removes the cleanup policy for an original runtime that may still be
// running. Ordinary reconciliation observes a late guest shutdown afterward.
func (s transitionService) relinquishShutdown(ctx context.Context, machine domain.Machine, resumed bool) (domain.Machine, error) {
	return s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		if current.Runtime == nil || current.Runtime.Generation != machine.Runtime.Generation ||
			current.Runtime.Phase != domain.RuntimeCleaning ||
			(current.State != domain.MachineRunning && current.State != domain.MachineFrozen) {
			return nil
		}
		current.Runtime = cloneRuntime(current.Runtime)
		current.Runtime.Phase = domain.RuntimeRunning
		if resumed {
			current.State = domain.MachineRunning
		}
		return nil
	})
}
