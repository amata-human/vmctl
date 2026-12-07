// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"reflect"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// The boot core has no store, context, clock, random source, or provider. A step
// computes a proposal. The caller must persist it under the machine claim before
// executing the next effect. Failed/unknown writes are re-read by the shell.
type bootEventKind uint8

const (
	bootContinue bootEventKind = iota
	bootAcceptStart
	bootAcceptRestart
	bootRuntimePrepared
	bootRuntimeLaunching
	bootExecutionGate
	bootRuntimeObserved
	bootExecutionCommitted
	bootAbsentCleared
	bootIntentCancelled
	bootOriginalStopped
	bootCleaning
	bootStopped
	bootIntentJoined
)

type bootAction uint8

const (
	bootDone bootAction = iota
	bootSave
	bootPrepare
	bootObserve
	bootShutdown
	bootResume
	bootCommit
	bootRelease
)

// IDs, observations, time, and provider-produced runtime locators are inputs.
// ExpectedRuntime is a transaction fence, not permission to overwrite state.
type bootEvent struct {
	RestoreExecution   string
	LeavePaused        bool
	Kind               bootEventKind
	IntentID           string
	Generation         string
	OperationID        string
	Force              bool
	Accelerator        acceleration.Policy
	ExpectedState      domain.MachineState
	ExpectedRuntime    *domain.Runtime
	Runtime            *domain.Runtime
	Observation        backend.BootObservation
	At                 time.Time
	Recovered          bool
	RelinquishShutdown bool
	Operation          string
}

type bootDecision struct {
	Machine domain.Machine
	Action  bootAction
}

func stepBoot(machine domain.Machine, event bootEvent) (bootDecision, error) {
	next := machine
	action := bootSave
	switch event.Kind {
	case bootContinue:
		if machine.BootIntent == nil {
			return bootDecision{machine, bootDone}, nil
		}
		if machine.BootIntent.RestoreExecution != "" {
			return bootDecision{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "checkpoint restore was interrupted", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: "remove the partial stack with 'vm stack down --force <stack>' and retry stack restore"}
		}
		if machine.Runtime != nil && machine.BootIntent.OriginalGeneration == machine.Runtime.Generation &&
			(machine.State == domain.MachineRunning || machine.State == domain.MachineFrozen) {
			return bootDecision{machine, bootShutdown}, nil
		}
		if machine.State != domain.MachineStopped {
			return bootDecision{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "durable machine restart has an invalid saved state",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}},
				Hint:   "inspect the machine restart record before retrying reconciliation"}
		}
		if machine.BootIntent.Obstruction != "" {
			return bootDecision{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "accepted boot is obstructed",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "reason", Value: machine.BootIntent.Obstruction}}}
		}
		if machine.Runtime != nil {
			action = bootObserve
		} else {
			action = bootPrepare
		}
	case bootAcceptStart:
		if machine.ForceStopID != "" && !event.Force {
			return bootDecision{}, stateRace("start", &machine, "completion of the pending forced stop")
		}
		if machine.BootIntent != nil {
			return bootDecision{machine, bootDone}, nil
		}
		if machine.State != domain.MachineStopped || machine.Runtime != nil {
			return bootDecision{}, stateRace("accept start", &machine, "stopped without a runtime")
		}
		if event.IntentID == "" {
			return bootDecision{}, invalidBootEvent("accepted intent identity is empty")
		}
		selection := machine
		if event.RestoreExecution != "" {
			// Resuming execution must not consume a selection for the next boot.
			selection.BootSetting = nil
		}
		intent := bootselection.Reserve(selection, event.IntentID)
		intent.PowerOperationID, intent.Accelerator = event.OperationID, event.Accelerator
		intent.RestoreExecution, intent.LeavePaused = event.RestoreExecution, event.LeavePaused
		if event.Force {
			intent.Force = true
			intent.OriginalGeneration = event.Generation
			next.ForceStopID = ""
		}
		next.BootIntent = &intent
		next.DesiredState = domain.MachineRunning
		if intent.LeavePaused {
			next.DesiredState = domain.MachineFrozen
		}
	case bootAcceptRestart:
		if machine.BootIntent != nil {
			return bootDecision{machine, bootDone}, nil
		}
		if machine.State != event.ExpectedState || machine.Runtime == nil || event.ExpectedRuntime == nil ||
			machine.Runtime.Generation != event.ExpectedRuntime.Generation || machine.Runtime.Phase != event.ExpectedRuntime.Phase {
			return bootDecision{}, stateRace("prepare restart", &machine, "the selected running runtime generation")
		}
		if (machine.State != domain.MachineRunning && machine.State != domain.MachineFrozen) ||
			(machine.Runtime.Phase != domain.RuntimeRunning && !(event.Force && machine.Runtime.Phase == domain.RuntimeCleaning)) {
			return bootDecision{}, invalid("restart", &machine, "running or frozen with a running runtime")
		}
		if event.IntentID == "" {
			return bootDecision{}, invalidBootEvent("accepted intent identity is empty")
		}
		intent := bootselection.Reserve(machine, event.IntentID)
		intent.PowerOperationID, intent.Accelerator = event.OperationID, event.Accelerator
		intent.OriginalGeneration, intent.Force = machine.Runtime.Generation, event.Force
		next.BootIntent = &intent
		if event.Force {
			next.ForceStopID = ""
		}
		next.DesiredState = domain.MachineRunning
	case bootRuntimePrepared:
		if machine.State != event.ExpectedState || machine.Runtime != nil || !bootIntentMatches(machine, event.IntentID) {
			return bootDecision{}, stateRace("start", &machine, string(event.ExpectedState)+" without a prepared runtime")
		}
		if event.Runtime == nil || event.Runtime.Generation == "" || event.Runtime.Phase != domain.RuntimePrepared {
			return bootDecision{}, invalidBootEvent("runtime preparation requires a prepared generation")
		}
		next.Runtime = cloneRuntime(event.Runtime)
	case bootRuntimeLaunching:
		if machine.State != event.ExpectedState || !reflect.DeepEqual(machine.Runtime, event.ExpectedRuntime) ||
			!bootIntentMatches(machine, event.IntentID) {
			return bootDecision{}, stateRace("start", &machine, "the prepared runtime generation")
		}
		if event.ExpectedRuntime == nil {
			return bootDecision{}, invalidBootEvent("launch requires a prepared runtime")
		}
		next.Runtime = cloneRuntime(event.ExpectedRuntime)
		next.Runtime.Phase = domain.RuntimeLaunching
	case bootExecutionGate:
		if !bootIntentMatches(machine, event.IntentID) || machine.Runtime == nil || event.Generation == "" ||
			machine.Runtime.Generation != event.Generation || machine.Runtime.Phase != domain.RuntimeLaunching {
			return bootDecision{}, stateRace("resume boot", &machine, "the accepted boot intent and launch generation")
		}
		return bootDecision{machine, bootResume}, nil
	case bootRuntimeObserved:
		if machine.BootIntent == nil || machine.Runtime == nil {
			return bootDecision{}, stateRace("observe boot", &machine, "the accepted boot intent and runtime generation")
		}
		switch event.Observation.State {
		case backend.BootPaused, backend.BootExecuting:
			if !event.Observation.Identity.Complete() {
				return bootDecision{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "accepted boot process identity is incomplete"}
			}
			saved := domain.ProcessIdentity{PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID}
			if saved.Complete() && saved != event.Observation.Identity {
				return bootDecision{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "accepted boot process identity changed"}
			}
			next.Runtime = cloneRuntime(machine.Runtime)
			next.Runtime.PID, next.Runtime.ProcessStartTime, next.Runtime.HostBootID = event.Observation.Identity.PID, event.Observation.Identity.StartTime, event.Observation.Identity.HostBootID
			if event.Observation.State == backend.BootPaused {
				action = bootResume
			} else {
				action = bootCommit
			}
		case backend.BootAbsent:
			action = bootRelease
		default:
			return bootDecision{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "accepted boot execution state is unknown"}
		}
	case bootExecutionCommitted:
		if !event.Recovered && machine.State != event.ExpectedState {
			return bootDecision{}, stateRace("start", &machine, string(event.ExpectedState))
		}
		if event.ExpectedRuntime != nil && !reflect.DeepEqual(machine.Runtime, event.ExpectedRuntime) {
			return bootDecision{}, stateRace("start", &machine, "the prepared runtime locator")
		}
		if !bootIntentMatches(machine, event.IntentID) || machine.State != event.ExpectedState ||
			(event.Generation != "" && (machine.Runtime == nil || machine.Runtime.Generation != event.Generation)) {
			return bootDecision{}, stateRace("finish boot", &machine, "the accepted intent and runtime generation")
		}
		if event.Runtime == nil {
			return bootDecision{}, invalidBootEvent("completion requires an executing runtime")
		}
		if machine.Runtime != nil && machine.Runtime.Generation != event.Runtime.Generation {
			return bootDecision{}, stateRace("finish boot", &machine, "the accepted intent and runtime generation")
		}
		next.Runtime = cloneRuntime(event.Runtime)
		next.Runtime.Phase, next.Runtime.StartedAt = domain.RuntimeRunning, event.At
		if event.Recovered && next.Runtime.BootID == "" {
			next.Runtime.BootID = "recovered-" + event.Generation
		}
		next.State = domain.MachineRunning
		if machine.BootIntent.RestoreExecution != "" && machine.BootIntent.LeavePaused {
			next.State = domain.MachineFrozen
		}
		next.ReadinessObservation, next.HealthObservation = nil, nil
		if err := bootselection.Complete(&next, event.IntentID); err != nil {
			return bootDecision{}, err
		}
	case bootAbsentCleared:
		if !bootIntentMatches(machine, event.IntentID) || machine.Runtime == nil ||
			machine.Runtime.Generation != event.Generation || machine.State != domain.MachineStopped {
			return bootDecision{}, stateRace("retry boot", &machine, "the absent accepted runtime generation")
		}
		next.Runtime = nil
	case bootIntentJoined:
		expected := "the pending restart intent"
		if event.Operation == "join boot" {
			expected = "the accepted boot intent"
		}
		if !bootIntentMatches(machine, event.IntentID) {
			return bootDecision{}, stateRace(event.Operation, &machine, expected)
		}
		intent := *machine.BootIntent
		if event.Force && event.OperationID != "" && machine.Runtime != nil && machine.Runtime.Generation == intent.OriginalGeneration && (!intent.Force || intent.PowerOperationID != event.OperationID) {
			intent.ID = event.OperationID
		}
		intent.Force = intent.Force || event.Force
		if event.Force {
			next.ForceStopID = ""
			next.DesiredState = domain.MachineRunning
		}
		if event.OperationID != "" {
			intent.PowerOperationID = event.OperationID
		}
		next.BootIntent = &intent
	case bootIntentCancelled:
		if machine.BootIntent == nil {
			return bootDecision{machine, bootDone}, nil
		}
		original := machine.State == domain.MachineRunning || machine.State == domain.MachineFrozen
		if event.RelinquishShutdown && original && machine.Runtime != nil && machine.Runtime.Phase == domain.RuntimeCleaning {
			next.Runtime = cloneRuntime(machine.Runtime)
			next.Runtime.Phase = domain.RuntimeRunning
		}
		next.BootIntent = nil
	case bootOriginalStopped:
		if !bootIntentMatches(machine, event.IntentID) || machine.Runtime == nil ||
			machine.Runtime.Generation != event.Generation || machine.Runtime.Phase != domain.RuntimeCleaning {
			return bootDecision{}, stateRace("continue restart", &machine, "the cleaning runtime generation and durable restart intent")
		}
		next.State, next.Runtime = domain.MachineStopped, nil
		next.ReadinessObservation, next.HealthObservation = nil, nil
	case bootCleaning:
		if machine.State != event.ExpectedState || machine.Runtime == nil || machine.Runtime.Generation != event.Generation {
			return bootDecision{}, stateRace(event.Operation, &machine, "the selected runtime generation")
		}
		next.Runtime = cloneRuntime(machine.Runtime)
		next.Runtime.Phase = domain.RuntimeCleaning
	case bootStopped:
		if machine.State != event.ExpectedState || (event.Generation != "" &&
			(machine.Runtime == nil || machine.Runtime.Generation != event.Generation)) {
			return bootDecision{}, stateRace(event.Operation, &machine, string(event.ExpectedState))
		}
		next.State, next.Runtime = domain.MachineStopped, nil
		next.ReadinessObservation, next.HealthObservation = nil, nil
	default:
		return bootDecision{}, invalidBootEvent("unknown boot event")
	}
	return bootDecision{next, action}, nil
}

func bootIntentMatches(machine domain.Machine, id string) bool {
	return id != "" && machine.BootIntent != nil && machine.BootIntent.ID == id
}

func invalidBootEvent(reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine boot event is invalid", Fields: []diagnostic.Field{{Label: "reason", Value: reason}}}
}

// applyBoot is used inside the existing focused SQLite transactions. It applies
// a successful proposal only; a rejected event cannot partially mutate a row.
func applyBoot(machine *domain.Machine, event bootEvent) error {
	decision, err := stepBoot(*machine, event)
	if err != nil {
		return err
	}
	*machine = decision.Machine
	return nil
}
