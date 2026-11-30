// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "time"

type PowerAction string

const (
	PowerActionOn               PowerAction = "On"
	PowerActionForceOn          PowerAction = "ForceOn"
	PowerActionForceOff         PowerAction = "ForceOff"
	PowerActionGracefulShutdown PowerAction = "GracefulShutdown"
	PowerActionGracefulRestart  PowerAction = "GracefulRestart"
	PowerActionForceRestart     PowerAction = "ForceRestart"
	PowerActionPowerCycle       PowerAction = "PowerCycle"
	PowerActionACPowerCycle     PowerAction = "ACPowerCycle"
)

func (a PowerAction) Valid() bool {
	switch a {
	case PowerActionOn, PowerActionForceOn, PowerActionForceOff,
		PowerActionGracefulShutdown, PowerActionGracefulRestart,
		PowerActionForceRestart, PowerActionPowerCycle, PowerActionACPowerCycle:
		return true
	default:
		return false
	}
}

type PowerOperationStatus string

const (
	PowerOperationAccepted   PowerOperationStatus = "accepted"
	PowerOperationRunning    PowerOperationStatus = "running"
	PowerOperationSucceeded  PowerOperationStatus = "succeeded"
	PowerOperationFailed     PowerOperationStatus = "failed"
	PowerOperationCanceled   PowerOperationStatus = "canceled"
	PowerOperationSuperseded PowerOperationStatus = "superseded"
)

func (s PowerOperationStatus) Active() bool {
	return s == PowerOperationAccepted || s == PowerOperationRunning
}

type PowerOperationFailure struct {
	Code    string `json:"code"`
	Summary string `json:"summary"`
}

type PowerOperation struct {
	// InitialRuntimeGeneration identifies the runtime this restart replaces.
	// It is internal recovery state, not part of the BMC wire contract.
	InitialRuntimeGeneration string                 `json:"-"`
	ID                       string                 `json:"id"`
	SourceBMCMachineID       string                 `json:"source_bmc_machine_id"`
	TargetMachineID          string                 `json:"target_machine_id"`
	Action                   PowerAction            `json:"action"`
	Status                   PowerOperationStatus   `json:"status"`
	Phase                    string                 `json:"phase,omitempty"`
	RetryOfOperationID       string                 `json:"retry_of_operation_id,omitempty"`
	SupersededByOperationID  string                 `json:"superseded_by_operation_id,omitempty"`
	Failure                  *PowerOperationFailure `json:"failure,omitempty"`
	RecommendedAction        PowerAction            `json:"recommended_action,omitempty"`
	CreatedAt                time.Time              `json:"created_at,omitempty"`
	UpdatedAt                time.Time              `json:"updated_at,omitempty"`
}
