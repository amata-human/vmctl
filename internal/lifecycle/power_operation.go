// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// PowerControl is the lifecycle boundary for accepted management operations.
// Brokers retain peer authorization and operation admission; they cannot mutate
// machine restart intent or choose how that intent is recovered.
type PowerControl interface {
	ApplyShutdownOperation(context.Context, domain.PowerOperation) (domain.Machine, error)
	RequestPowerRestart(context.Context, string, bool, string, string) (domain.Machine, error)
	RecoverPowerRestart(context.Context, domain.PowerOperation) error
	FailPowerOperation(context.Context, PowerFailure) error
}

var _ PowerControl = MachineService{}

// ApplyShutdownOperation verifies that the durable request still owns the target.
func (s MachineService) ApplyShutdownOperation(ctx context.Context, op domain.PowerOperation) (domain.Machine, error) {
	switch op.Action {
	case domain.PowerActionForceOff:
		return s.ApplyForceStop(ctx, op.TargetMachineID, op.ID)
	case domain.PowerActionGracefulShutdown:
		return s.stopForPowerOperation(ctx, op.TargetMachineID, op.ID)
	default:
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "power operation does not request shutdown", Fields: []diagnostic.Field{{Label: "action", Value: string(op.Action)}}}
	}
}

type PowerFailure struct {
	Operation   domain.PowerOperation
	Code        string
	Summary     string
	Recommended domain.PowerAction
	At          time.Time
}

// Decide against the current runtime and its BMC owner in one transaction.
// Shutdown may finish between broker admission and reserving the reboot.
func (s MachineService) acceptForcedPowerRestart(ctx context.Context, target, generation, owner string) (domain.Machine, error) {
	claimNeeded := errors.New("pending force stop requires the machine claim")
	reserve := func(target string, claimed bool) (domain.Machine, error) {
		return s.store.UpdatePowerIntent(ctx, target, owner, func(m *domain.Machine) error {
			// A pending stop can be superseded until its worker owns the claim.
			// Never take the machine claim while holding this database transaction.
			if m.ForceStopID != "" && !claimed {
				return claimNeeded
			}
			if generation != "" && m.Runtime != nil && m.Runtime.Generation != generation && (m.BootIntent == nil || m.BootIntent.PowerOperationID != owner) {
				return nil
			}
			if m.BootIntent != nil {
				return applyBoot(m, bootEvent{Kind: bootIntentJoined, IntentID: m.BootIntent.ID, OperationID: owner, Force: true, Operation: "force restart"})
			}
			event := bootEvent{Kind: bootAcceptRestart, IntentID: owner, OperationID: owner, Force: true, ExpectedState: m.State, ExpectedRuntime: m.Runtime}
			var options backend.StartOptions
			if m.Runtime != nil {
				options.Accelerator = m.Runtime.Accelerator
			} else if generation != "" && m.State == domain.MachineStopped {
				event.Kind = bootAcceptStart
				event.Generation = generation
			} else {
				return invalid("restart", m, "running or frozen with a running runtime")
			}
			normalized, err := normalizedStartOptions(options)
			if err != nil {
				return err
			}
			event.Accelerator = normalized.Accelerator
			return applyBoot(m, event)
		})
	}
	machine, err := reserve(target, false)
	if errors.Is(err, claimNeeded) {
		machine, err = withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Machine, error) { return reserve(id, true) })
	}
	if diagnostic.IsCode(err, diagnostic.CodeConflict) {
		// The replacement boot may already have committed this operation.
		op, readErr := s.store.PowerOperation(ctx, owner)
		if readErr != nil {
			return machine, diagnostic.WithRelated(err, readErr)
		}
		if op.Status == domain.PowerOperationSucceeded && op.TargetMachineID == target {
			return s.store.Resolve(ctx, target)
		}
	}
	return machine, err
}

// RecoverPowerRestart reserves only the original runtime, or upgrades intent
// belonging to this operation. It never reboots an already-started replacement.
func (s MachineService) RecoverPowerRestart(ctx context.Context, operation domain.PowerOperation) error {
	machine, err := s.store.Resolve(ctx, operation.TargetMachineID)
	if err != nil {
		return err
	}
	if operation.Action == domain.PowerActionOn || operation.Action == domain.PowerActionForceOn {
		if machine.BootIntent != nil || machine.State == domain.MachineRunning {
			return nil
		}
		if operation.Phase != "accepted" && operation.Phase != "executing" {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "accepted power-on intent was canceled or completed"}
		}
		_, err := s.RequestStart(ctx, operation.TargetMachineID, operation.ID)
		return err
	}
	if machine.BootIntent != nil {
		if machine.BootIntent.PowerOperationID != operation.ID {
			if machine.BootIntent.PowerOperationID == "" {
				// The daemon may have exited after admitting a force override
				// of a CLI shutdown and before transferring the boot reservation.
				if operation.Action != domain.PowerActionGracefulRestart && operation.InitialRuntimeGeneration != "" && machine.BootIntent.OriginalGeneration == operation.InitialRuntimeGeneration && (operation.Phase == "accepted" || operation.Phase == "executing") {
					_, err := s.RequestPowerRestart(ctx, machine.ID, true, operation.InitialRuntimeGeneration, operation.ID)
					return err
				}
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart intent was replaced by another operation"}
			}
			previous, err := s.store.PowerOperation(ctx, machine.BootIntent.PowerOperationID)
			if err != nil {
				return err
			}
			if previous.SupersededByOperationID != operation.ID {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart intent was replaced by another operation"}
			}
		}
		if (operation.Action != domain.PowerActionGracefulRestart && !machine.BootIntent.Force) || machine.BootIntent.PowerOperationID != operation.ID {
			_, err := s.RequestPowerRestart(ctx, operation.TargetMachineID, operation.Action != domain.PowerActionGracefulRestart, operation.InitialRuntimeGeneration, operation.ID)
			return err
		}
		return nil
	}
	if operation.InitialRuntimeGeneration == "" {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart recovery has no original runtime identity",
			Hint: "inspect the target and submit a new power request"}
	}
	if machine.Runtime != nil && machine.Runtime.Generation != operation.InitialRuntimeGeneration {
		return nil
	}
	if operation.Phase != "accepted" && operation.Phase != "executing" {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart intent was canceled before a replacement started"}
	}
	// A crash may precede the acceptance-time reservation. Only the original
	// runtime is eligible for that reservation; a replacement must not restart.
	_, err = s.RequestPowerRestart(ctx, operation.TargetMachineID, operation.Action != domain.PowerActionGracefulRestart, operation.InitialRuntimeGeneration, operation.ID)
	return err
}

// FailPowerOperation records the caller result without canceling accepted boot intent.
func (s MachineService) FailPowerOperation(ctx context.Context, failure PowerFailure) (returnErr error) {
	operation := failure.Operation
	current, err := s.store.PowerOperation(ctx, operation.ID)
	if err != nil {
		return err
	}
	if !current.Status.Active() {
		return nil
	}
	recommended := failure.Recommended
	target, err := s.store.Resolve(ctx, operation.TargetMachineID)
	if err != nil {
		return err
	}
	if target.BootIntent != nil && target.BootIntent.PowerOperationID == operation.ID {
		recommended = ""
	}
	at := failure.At.UTC().Format(time.RFC3339Nano)
	switch operation.Action {
	case domain.PowerActionGracefulRestart, domain.PowerActionForceRestart, domain.PowerActionPowerCycle, domain.PowerActionACPowerCycle, domain.PowerActionForceOff:
		release, err := s.store.ClaimMachineOperation(ctx, operation.TargetMachineID)
		if err != nil {
			return err
		}
		defer func() { returnErr = diagnostic.WithRelated(returnErr, release()) }()
		return s.store.FailPowerRestart(ctx, operation.ID, failure.Code, failure.Summary, recommended, at)
	default:
		return s.store.FailPowerOperation(ctx, operation.ID, failure.Code, failure.Summary, recommended, at)
	}
}
