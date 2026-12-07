// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type MachineStore interface {
	CompleteBoot(context.Context, string, string, func(*domain.Machine) error) (domain.Machine, error)
	Resolve(context.Context, string) (domain.Machine, error)
	VerifyMachineImage(context.Context, domain.Machine) error
	Update(context.Context, string, func(*domain.Machine) error) (domain.Machine, error)
}

type operation string

const (
	operationCreate    operation = "create"
	operationClone     operation = "clone"
	operationStart     operation = "start"
	operationRestart   operation = "restart"
	operationStop      operation = "stop"
	operationKill      operation = "kill"
	operationFreeze    operation = "freeze"
	operationUnfreeze  operation = "unfreeze"
	operationPublish   operation = "publish"
	operationUnpublish operation = "unpublish"
	operationDestroy   operation = "destroy"
)

type transitionTarget struct {
	MachineID    string
	CurrentState domain.MachineState
	ResultState  domain.MachineState
}

type transitionChange struct {
	desiredRevision  int64
	operation        operation
	target           transitionTarget
	prepareNetwork   bool
	releaseNetwork   bool
	resumeBeforeStop bool
	startOptions     backend.StartOptions
}

func (s transitionService) prepareStart(ctx context.Context, target string, options ...backend.StartOptions) (transitionChange, error) {
	machine, err := s.resolveTransition(ctx, target, operationStart)
	if err != nil {
		return transitionChange{}, err
	}
	if err := s.verifyMachineImage(ctx, machine); err != nil {
		return transitionChange{}, err
	}
	return s.startChange(machine, options...)
}

func (s transitionService) verifyMachineImage(ctx context.Context, machine domain.Machine) error {
	timeout := s.config().ImageValidationTimeout
	validationCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := s.Store.VerifyMachineImage(validationCtx, machine)
	err = diagnostic.WithTimeoutSetting(ctx, validationCtx, err, "image-validation", timeout,
		diagnostic.Field{Label: "machine", Value: machine.Name}, diagnostic.Field{Label: "phase", Value: "image validation"})
	return s.phaseTimeout(ctx, validationCtx, machine.Name, "image validation", timeout, err)
}

func (s transitionService) phaseTimeout(parent, phase context.Context, machine, phaseName string, timeout time.Duration, err error) error {
	if err == nil || parent.Err() != nil || !errors.Is(context.Cause(phase), context.DeadlineExceeded) {
		return err
	}
	if primary := diagnostic.Primary(err); primary != nil && primary.Code == diagnostic.CodeTimeout && primary.Hint != "" {
		return err
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeTimeout, Summary: "machine operation phase timed out",
		Fields: []diagnostic.Field{
			{Label: "machine", Value: machine},
			{Label: "phase", Value: phaseName},
			{Label: "configured timeout", Value: timeout.String()},
		},
		Cause: err,
	}
}

func (s transitionService) startChange(machine domain.Machine, options ...backend.StartOptions) (transitionChange, error) {
	change := newTransition(operationStart, machine, domain.MachineRunning)
	if len(options) != 0 {
		change.startOptions = options[0]
	}
	normalized, err := normalizedStartOptions(change.startOptions)
	if err != nil {
		return transitionChange{}, err
	}
	if machine.BootIntent != nil && machine.BootIntent.RestoreExecution != "" {
		normalized.RestoreExecution = machine.BootIntent.RestoreExecution
		normalized.LeavePaused = machine.BootIntent.LeavePaused
	}
	if normalized.LeavePaused {
		change.target.ResultState = domain.MachineFrozen
	}
	change.startOptions = normalized
	change.prepareNetwork = s.Network != nil
	return change, nil
}

func normalizedStartOptions(options backend.StartOptions) (backend.StartOptions, error) {
	policy, err := acceleration.Parse(string(options.Accelerator))
	if err != nil {
		return backend.StartOptions{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine accelerator policy is invalid",
			Fields: []diagnostic.Field{
				{Label: "received accelerator", Value: string(options.Accelerator)},
				{Label: "supported accelerators", Value: "auto, kvm, tcg"},
			},
			Cause: err,
		}
	}
	options.Accelerator = policy
	return options, nil
}

func (s transitionService) prepareStop(ctx context.Context, target string) (transitionChange, error) {
	machine, err := s.resolveTransition(ctx, target, operationStop)
	if err != nil {
		return transitionChange{}, err
	}
	change := newTransition(operationStop, machine, domain.MachineStopped)
	change.resumeBeforeStop = machine.State == domain.MachineFrozen
	change.releaseNetwork = s.Network != nil
	return change, nil
}

func (s transitionService) prepareKill(ctx context.Context, target string) (transitionChange, error) {
	machine, err := s.resolveTransition(ctx, target, operationKill)
	if err != nil {
		return transitionChange{}, err
	}
	change := newTransition(operationKill, machine, domain.MachineStopped)
	change.releaseNetwork = s.Network != nil
	return change, nil
}

func (s transitionService) prepareFreeze(ctx context.Context, target string) (transitionChange, error) {
	machine, err := s.resolveTransition(ctx, target, operationFreeze)
	if err != nil {
		return transitionChange{}, err
	}
	return newTransition(operationFreeze, machine, domain.MachineFrozen), nil
}

func (s transitionService) prepareUnfreeze(ctx context.Context, target string) (transitionChange, error) {
	machine, err := s.resolveTransition(ctx, target, operationUnfreeze)
	if err != nil {
		return transitionChange{}, err
	}
	return newTransition(operationUnfreeze, machine, domain.MachineRunning), nil
}

func newTransition(operation operation, machine domain.Machine, result domain.MachineState) transitionChange {
	return transitionChange{
		operation:       operation,
		desiredRevision: machine.DesiredRevision,
		target:          transitionTarget{MachineID: machine.ID, CurrentState: machine.State, ResultState: result},
	}
}

func (s transitionService) resolveTransition(ctx context.Context, target string, operation operation) (domain.Machine, error) {
	machine, err := s.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	want := requiredState(operation)
	if machine.State == domain.MachineStopped && machine.Runtime != nil {
		if operation == operationKill {
			return machine, nil
		}
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine runtime recovery is required",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "requested operation", Value: operationLabel(operation)}, {Label: "runtime generation", Value: machine.Runtime.Generation}, {Label: "runtime phase", Value: string(machine.Runtime.Phase)}},
			Hint:   "inspect the machine runtime before retrying",
		}
	}
	if operation == operationKill && machine.State == domain.MachineStopped {
		return domain.Machine{}, invalid(operationLabel(operation), &machine, "running or frozen, or a stopped machine with an unresolved runtime")
	}
	if machine.Runtime != nil && machine.Runtime.Phase != domain.RuntimeRunning {
		if operation == operationKill || operation == operationStop && machine.Runtime.Phase == domain.RuntimeCleaning {
			return machine, nil
		}
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine runtime recovery is required",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "requested operation", Value: operationLabel(operation)}, {Label: "runtime generation", Value: machine.Runtime.Generation}, {Label: "runtime phase", Value: string(machine.Runtime.Phase)}},
			Hint:   "inspect the machine runtime before retrying",
		}
	}
	if !stateAllowed(operation, machine.State) {
		return domain.Machine{}, invalid(operationLabel(operation), &machine, want)
	}
	return machine, nil
}

func stateAllowed(operation operation, current domain.MachineState) bool {
	switch operation {
	case operationStart, operationRestart:
		return current == domain.MachineStopped
	case operationStop:
		return current == domain.MachineRunning || current == domain.MachineFrozen
	case operationKill:
		return current == domain.MachineStopped || current == domain.MachineRunning || current == domain.MachineFrozen
	case operationFreeze:
		return current == domain.MachineRunning
	case operationUnfreeze:
		return current == domain.MachineFrozen
	default:
		return false
	}
}

func requiredState(operation operation) string {
	switch operation {
	case operationStart, operationRestart:
		return "stopped"
	case operationStop, operationKill:
		return "running or frozen"
	case operationFreeze:
		return "running"
	case operationUnfreeze:
		return "frozen"
	default:
		return "known"
	}
}

func operationLabel(operation operation) string {
	if operation == operationKill {
		return "force stop"
	}
	return string(operation)
}
