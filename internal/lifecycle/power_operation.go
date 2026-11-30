// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// PowerControl is the lifecycle boundary for accepted management operations.
// Brokers retain peer authorization and operation admission; they cannot mutate
// machine restart intent or choose how that intent is recovered.
type PowerControl interface {
	RequestPowerRestart(context.Context, string, bool, string, string) (domain.Machine, error)
	RecoverPowerRestart(context.Context, domain.PowerOperation) error
	FailPowerOperation(context.Context, PowerFailure) error
}

var _ PowerControl = MachineService{}

type PowerFailure struct {
	Operation   domain.PowerOperation
	Code        string
	Summary     string
	Recommended domain.PowerAction
	At          time.Time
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
