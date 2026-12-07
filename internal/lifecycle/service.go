// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/tpmclear"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

var (
	ErrInvalidState             = errors.New("invalid machine state")
	ErrRuntimeStateDisagreement = errors.New("machine runtime and saved state may disagree")
)

type appliedTransitionContextCause struct {
	cause error
}

func (e *appliedTransitionContextCause) Error() string { return e.cause.Error() }
func (e *appliedTransitionContextCause) Unwrap() error { return e.cause }

// IsAppliedTransitionContextError reports whether the primary error says a
// lifecycle transition was durably applied after its operation context ended.
// Related cleanup failures make the error unsafe to treat as success.
func IsAppliedTransitionContextError(err error) bool {
	primary := diagnostic.Primary(err)
	if primary == nil || len(primary.Related) != 0 {
		return false
	}
	var applied *appliedTransitionContextCause
	return errors.As(primary.Cause, &applied)
}

type transitionService struct {
	StateDirectory string
	Store          MachineStore
	Backend        backend.VM
	Network        network.Manager
	Config         vmdconfig.VMDConfig
	Now            func() time.Time
	BeforeStart    func(context.Context, domain.Machine) error
}

func (s transitionService) config() vmdconfig.VMDConfig {
	if s.Config == (vmdconfig.VMDConfig{}) {
		return vmdconfig.Default()
	}
	return s.Config
}

func (s transitionService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s transitionService) executeStart(ctx context.Context, change transitionChange, machine domain.Machine) (domain.Machine, error) {
	logging.Debug(ctx, "machine runtime start transition entered", runtimeLogArguments(machine)...)
	if machine.BootIntent == nil {
		id, err := identifier.NewCompact()
		if err != nil {
			return domain.Machine{}, err
		}
		accepted, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
			return applyBoot(current, bootEvent{Kind: bootAcceptStart, IntentID: id, Accelerator: change.startOptions.Accelerator, RestoreExecution: change.startOptions.RestoreExecution, LeavePaused: change.startOptions.LeavePaused})
		})
		if err != nil {
			return domain.Machine{}, err
		}
		machine = accepted
	}

	if s.BeforeStart != nil {
		if err := s.BeforeStart(ctx, machine); err != nil {
			return domain.Machine{}, err
		}
	}
	options, err := s.runtimeStartOptions(ctx, machine, change.startOptions)
	if err != nil {
		return domain.Machine{}, err
	}
	change.startOptions = options
	if machine.BootIntent == nil {
		return domain.Machine{}, stateRace("start", &machine, "an accepted boot intent")
	}
	intentID := machine.BootIntent.ID
	launchMachine := machine
	var attachment domain.NetworkAttachment
	if change.prepareNetwork {
		var err error
		attachment, err = s.Network.Prepare(ctx, launchMachine)
		if err != nil {
			return domain.Machine{}, err
		}
	}
	pendingRuntime, err := s.preparePendingRuntime(ctx, launchMachine, attachment, change.startOptions)
	if err != nil {
		return domain.Machine{}, s.releaseFailedStartNetwork(ctx, machine, attachment, change.prepareNetwork, err)
	}
	if pendingRuntime != nil {
		pending, saveErr := s.savePendingRuntime(ctx, change, machine, pendingRuntime)
		if saveErr != nil {
			return domain.Machine{}, s.releaseFailedStartNetwork(ctx, machine, attachment, change.prepareNetwork, saveErr)
		}
		machine = pending
		logging.Debug(ctx, "pending machine runtime state saved", runtimeLogArguments(machine)...)
		launching, launchSaveErr := s.markPendingRuntimeLaunching(ctx, change, machine, pendingRuntime)
		if launchSaveErr != nil {
			cleanupCtx, cancelCleanup := s.startCleanupContext(ctx)
			defer cancelCleanup()
			return domain.Machine{}, s.finishPendingStartCleanup(cleanupCtx, machine, attachment, change.prepareNetwork, pendingRuntime, launchSaveErr, nil)
		}
		machine = launching
		pendingRuntime = cloneRuntime(launching.Runtime)
	}
	launchMachine = machine
	launchCtx, cancelLaunch := context.WithCancelCause(ctx)
	launchTimer := time.AfterFunc(s.config().RuntimeLaunchTimeout, func() {
		cancelLaunch(context.DeadlineExceeded)
	})
	runtime, err := action.DoValue(launchCtx, "launch machine runtime", func() (*domain.Runtime, error) {
		if starter, ok := s.Backend.(backend.BootGatedStarter); ok {
			return starter.StartWithBootGate(launchCtx, launchMachine, attachment, change.startOptions, func(commitCtx context.Context) error {
				return s.checkBootIntent(commitCtx, machine, intentID)
			})
		}
		return s.Backend.Start(launchCtx, launchMachine, attachment, change.startOptions)
	})
	launched := machine
	launched.Runtime = runtime
	logging.Debug(ctx, "machine runtime launch returned", runtimeLogArguments(launched)...)
	if normalizeErr := normalizeRuntimeAccelerator(machine.Name, runtime, change.startOptions.Accelerator); normalizeErr != nil {
		if err == nil {
			err = normalizeErr
		} else {
			err = diagnostic.WithRelated(err, normalizeErr)
		}
	}
	launchTimer.Stop()
	err = s.phaseTimeout(ctx, launchCtx, machine.Name, "runtime launch", s.config().RuntimeLaunchTimeout, err)
	if err != nil {
		cancelLaunch(context.Canceled)
		if pendingRuntime == nil {
			return domain.Machine{}, s.releaseFailedStartNetwork(ctx, machine, attachment, change.prepareNetwork, err)
		}
		return domain.Machine{}, err
	}

	if pendingRuntime != nil && !runtimeMatchesPreparation(pendingRuntime, runtime) {
		mismatch := invalidMachineOperation(transitionChange{operation: operationStart, target: transitionTarget{MachineID: machine.ID}})
		return domain.Machine{}, mismatch
	}

	runtime.StartedAt = s.now().UTC()

	running, err := s.Store.CompleteBoot(ctx, machine.ID, intentID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootExecutionCommitted, IntentID: intentID,
			ExpectedState: change.target.CurrentState, ExpectedRuntime: pendingRuntime,
			Runtime: runtime, At: runtime.StartedAt})
	})
	if err != nil {
		observed, observeErr := s.Store.Resolve(ctx, machine.ID)
		if observeErr == nil && startStateApplied(observed, change, runtime) {
			return observed, nil
		}
		return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime completion could not be committed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: runtime.Generation}}, Cause: diagnostic.WithRelated(err, observeErr)}
	}

	logging.Debug(ctx, "machine runtime start transition committed", runtimeLogArguments(running)...)
	return running, nil
}

func runtimeMatchesPreparation(prepared, runtime *domain.Runtime) bool {
	if prepared == nil || runtime == nil {
		return false
	}
	observed := cloneRuntime(runtime)
	observed.Phase = prepared.Phase
	observed.PID = 0
	observed.ProcessStartTime = 0
	observed.HostBootID = ""
	for index := range observed.NICs {
		observed.NICs[index].Phase = domain.RuntimeNICPrepared
	}
	return reflect.DeepEqual(prepared, observed)
}

func (s transitionService) preparePendingRuntime(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	preparer, ok := s.Backend.(backend.StartPreparer)
	if !ok {
		return nil, nil
	}
	runtime, err := preparer.PrepareStart(ctx, machine, attachment, options)
	if err != nil {
		return nil, err
	}
	if runtime == nil || runtime.PIDFile == "" || runtime.QMPPath == "" {
		return nil, invalidMachineOperation(transitionChange{operation: operationStart, target: transitionTarget{MachineID: machine.ID}})
	}
	if runtime.Generation == "" || runtime.Phase != domain.RuntimePrepared {
		return nil, invalidMachineOperation(transitionChange{operation: operationStart, target: transitionTarget{MachineID: machine.ID}})
	}
	planned := machine
	planned.Runtime = runtime
	logging.Debug(ctx, "pending machine runtime PID path prepared", runtimeLogArguments(planned)...)
	if err := normalizeRuntimeAccelerator(machine.Name, runtime, options.Accelerator); err != nil {
		return nil, err
	}
	return runtime, nil
}

func normalizeRuntimeAccelerator(machine string, runtime *domain.Runtime, fallback acceleration.Policy) error {
	if runtime == nil {
		return nil
	}
	value := runtime.Accelerator
	if value == "" {
		value = fallback
	}
	policy, err := acceleration.Parse(string(value))
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "machine runtime reported an invalid accelerator policy",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "reported accelerator", Value: string(value)}},
			Cause:  err,
		}
	}
	runtime.Accelerator = policy
	return nil
}

func (s transitionService) savePendingRuntime(ctx context.Context, change transitionChange, machine domain.Machine, runtime *domain.Runtime) (domain.Machine, error) {
	pending, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		intentID := ""
		if machine.BootIntent != nil {
			intentID = machine.BootIntent.ID
		}
		return applyBoot(current, bootEvent{Kind: bootRuntimePrepared, IntentID: intentID,
			ExpectedState: change.target.CurrentState, Runtime: runtime})
	})
	if err == nil {
		return pending, nil
	}
	observed, observeErr := s.Store.Resolve(ctx, machine.ID)
	if observeErr == nil && observed.State == change.target.CurrentState && reflect.DeepEqual(observed.Runtime, runtime) {
		return observed, nil
	}
	return domain.Machine{}, diagnostic.WithRelated(err, observeErr)
}

func (s transitionService) markPendingRuntimeLaunching(ctx context.Context, change transitionChange, machine domain.Machine, expected *domain.Runtime) (domain.Machine, error) {
	launching, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		intentID := ""
		if machine.BootIntent != nil {
			intentID = machine.BootIntent.ID
		}
		return applyBoot(current, bootEvent{Kind: bootRuntimeLaunching, IntentID: intentID,
			ExpectedState: change.target.CurrentState, ExpectedRuntime: expected})
	})
	if err == nil {
		return launching, nil
	}
	observed, observeErr := s.Store.Resolve(ctx, machine.ID)
	if observeErr == nil && observed.State == change.target.CurrentState && observed.Runtime != nil &&
		observed.Runtime.Generation == expected.Generation && observed.Runtime.Phase == domain.RuntimeLaunching {
		return observed, nil
	}
	return domain.Machine{}, diagnostic.WithRelated(err, observeErr)
}

func (s transitionService) finishPendingStartCleanup(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, prepareNetwork bool, prepared *domain.Runtime, primary, killErr error) error {
	var releaseErr error
	if killErr == nil && prepareNetwork {
		releaseErr = s.Network.Release(ctx, attachment)
	}
	var clearErr error
	if killErr == nil && releaseErr == nil {
		clearErr = s.clearPendingRuntime(ctx, machine.ID, prepared)
	}
	if killErr == nil && releaseErr == nil && clearErr == nil {
		return primary
	}
	return runtimeDisagreement(machine.Name, "start", "stopped with a prepared runtime", "running", primary, killErr, releaseErr, clearErr)
}

func (s transitionService) clearPendingRuntime(ctx context.Context, machineID string, expected *domain.Runtime) error {
	_, err := s.Store.Update(ctx, machineID, func(current *domain.Machine) error {
		if current.State != domain.MachineStopped || !reflect.DeepEqual(current.Runtime, expected) {
			return stateRace("clean up failed start", current, "stopped with the prepared runtime")
		}
		current.Runtime = nil
		return nil
	})
	if err == nil {
		return nil
	}
	observed, observeErr := s.Store.Resolve(ctx, machineID)
	if observeErr == nil && observed.State == domain.MachineStopped && observed.Runtime == nil {
		return nil
	}
	return diagnostic.WithRelated(err, observeErr)
}

func (s transitionService) releaseFailedStartNetwork(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, prepared bool, primary error) error {
	if !prepared {
		return primary
	}
	cleanupCtx, cancelCleanup := s.startCleanupContext(ctx)
	defer cancelCleanup()
	releaseErr := s.Network.Release(cleanupCtx, attachment)
	if releaseErr == nil {
		return primary
	}
	return runtimeDisagreement(machine.Name, "start", "stopped", "partially prepared", primary, releaseErr)
}

func (s transitionService) startCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), s.config().CleanupTimeout)
}

func (s transitionService) transitionFinalizationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), s.config().FinalizationTimeout)
}

func startStateApplied(machine domain.Machine, change transitionChange, runtime *domain.Runtime) bool {
	if machine.State != change.target.ResultState || machine.Runtime == nil || runtime == nil {
		return false
	}
	return machine.Runtime.Generation == runtime.Generation &&
		machine.Runtime.BootID == runtime.BootID && machine.Runtime.QMPPath == runtime.QMPPath
}

func (s transitionService) executeStop(ctx context.Context, change transitionChange, machine domain.Machine) (domain.Machine, error) {
	logging.Debug(ctx, "graceful machine runtime stop transition entered", runtimeLogArguments(machine)...)
	var err error
	machine, err = s.markRuntimeCleaning(ctx, change, machine)
	if err != nil {
		return domain.Machine{}, err
	}
	resumed := false
	if change.resumeBeforeStop {
		if err := s.Backend.Unfreeze(ctx, machine); err != nil {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine could not be resumed before stopping", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}, {Label: "required transition", Value: "frozen to running"}}, Hint: "retry unfreezing the machine before stopping it", Cause: err}
		}
		resumed = true
	}
	stopCtx, cancelStop := context.WithTimeout(ctx, s.config().GracefulShutdownTimeout)
	stopErr := s.gracefulShutdown(stopCtx, machine)
	cancelStop()
	if err := s.phaseTimeout(ctx, stopCtx, machine.Name, "graceful shutdown", s.config().GracefulShutdownTimeout, stopErr); err != nil {
		if errors.Is(context.Cause(ctx), invocation.ErrClientDisconnected) || errors.Is(context.Cause(ctx), invocation.ErrOperationPreempted) {
			finalizeCtx, cancelFinalize := s.transitionFinalizationContext(ctx)
			defer cancelFinalize()
			_, finalizeErr := s.relinquishShutdown(finalizeCtx, machine, resumed)
			return domain.Machine{}, diagnostic.WithRelated(err, finalizeErr)
		}
		if resumed {
			return domain.Machine{}, runtimeDisagreement(machine.Name, "stop", "frozen", "running", err)
		}
		return domain.Machine{}, err
	}
	logging.Debug(ctx, "graceful machine runtime process stop completed", runtimeLogArguments(machine)...)
	finalizeCtx, cancelFinalize := s.transitionFinalizationContext(ctx)
	defer cancelFinalize()
	if change.releaseNetwork && machine.Runtime != nil {
		attachment := runtimeAttachment(machine.Runtime)
		if err := s.Network.Release(finalizeCtx, attachment); err != nil {
			finalizeErr := &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine stopped but its saved state could not be updated", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}, {Label: "observed runtime state", Value: "stopped"}, {Label: "cleanup failure", Value: "machine networking"}}, Hint: fmt.Sprintf("run 'vm inspect %s' to reconcile its state", machine.Name), Cause: err}
			return domain.Machine{}, withContextError(finalizeErr, ctx)
		}
	}
	updated, err := s.Store.Update(finalizeCtx, machine.ID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootStopped, ExpectedState: change.target.CurrentState,
			Generation: machine.Runtime.Generation, Operation: "stop"})
	})
	if err != nil {
		observed, observeErr := s.Store.Resolve(finalizeCtx, machine.ID)
		if observeErr == nil && transitionStateApplied(observed, change) {
			return observed, completedTransitionContextError(ctx, change, machine)
		}
		finalizeErr := &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine stopped but its saved state could not be updated", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}, {Label: "observed runtime state", Value: "stopped"}}, Hint: fmt.Sprintf("run 'vm inspect %s' to reconcile its state", machine.Name), Cause: diagnostic.WithRelated(err, observeErr)}
		return domain.Machine{}, withContextError(finalizeErr, ctx)
	}
	logging.Debug(ctx, "graceful machine runtime stop state committed", runtimeLogArguments(updated)...)
	return updated, completedTransitionContextError(ctx, change, machine)
}

func completedTransitionContextError(ctx context.Context, change transitionChange, machine domain.Machine) error {
	ctxErr := ctx.Err()
	if ctxErr == nil {
		return nil
	}

	code := diagnostic.CodeUnavailable
	timing := "was canceled"
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
		timing = "timed out"
	}

	summary := "machine transition completed after the operation " + timing
	hint := "inspect the machine before issuing another lifecycle operation"
	switch change.operation {
	case operationStop, operationKill:
		summary = "machine stopped after the operation " + timing
		hint = fmt.Sprintf("run 'vm start %s' if the machine should be running", machine.Name)
	case operationFreeze:
		summary = "machine froze after the operation " + timing
		hint = fmt.Sprintf("run 'vm unpause %s' if the machine should be running", machine.Name)
	case operationUnfreeze:
		summary = "machine resumed after the operation " + timing
		hint = fmt.Sprintf("run 'vm pause %s' if the machine should remain paused", machine.Name)
	}

	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(change.target.ResultState)}},
		Hint:   hint, Cause: &appliedTransitionContextCause{cause: ctxErr},
	}
}

func withContextError(err error, ctx context.Context) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return diagnostic.WithRelated(err, ctxErr)
	}
	return err
}

func (s transitionService) executeKill(ctx context.Context, change transitionChange, machine domain.Machine) (domain.Machine, error) {
	logging.Debug(ctx, "forced machine runtime stop transition entered", runtimeLogArguments(machine)...)
	var err error
	machine, err = s.markRuntimeCleaning(ctx, change, machine)
	if err != nil {
		return domain.Machine{}, err
	}
	killCtx, cancelKill := context.WithTimeout(ctx, s.config().ForcedShutdownTimeout)
	killErr := s.Backend.Kill(killCtx, machine)
	cancelKill()
	if err := s.phaseTimeout(ctx, killCtx, machine.Name, "forced shutdown", s.config().ForcedShutdownTimeout, killErr); err != nil {
		return domain.Machine{}, err
	}
	logging.Debug(ctx, "forced machine runtime process stop completed", runtimeLogArguments(machine)...)
	finalizeCtx, cancelFinalize := s.transitionFinalizationContext(ctx)
	defer cancelFinalize()
	if change.releaseNetwork && machine.Runtime != nil {
		attachment := runtimeAttachment(machine.Runtime)
		if err := s.Network.Release(finalizeCtx, attachment); err != nil {
			finalizeErr := &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine stopped but its saved state could not be updated", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}, {Label: "observed runtime state", Value: "stopped"}, {Label: "cleanup failure", Value: "machine networking"}}, Hint: fmt.Sprintf("run 'vm inspect %s' to reconcile its state", machine.Name), Cause: err}
			return domain.Machine{}, withContextError(finalizeErr, ctx)
		}
	}
	updated, err := s.Store.Update(finalizeCtx, machine.ID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootStopped, ExpectedState: change.target.CurrentState,
			Generation: machine.Runtime.Generation, Operation: "force stop"})
	})
	if err != nil {
		observed, observeErr := s.Store.Resolve(finalizeCtx, machine.ID)
		if observeErr == nil && transitionStateApplied(observed, change) {
			return observed, completedTransitionContextError(ctx, change, machine)
		}
		finalizeErr := &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine stopped but its saved state could not be updated", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "saved state", Value: string(machine.State)}, {Label: "observed runtime state", Value: "stopped"}}, Hint: fmt.Sprintf("run 'vm inspect %s' to reconcile its state", machine.Name), Cause: diagnostic.WithRelated(err, observeErr)}
		return domain.Machine{}, withContextError(finalizeErr, ctx)
	}
	logging.Debug(ctx, "forced machine runtime stop state committed", runtimeLogArguments(updated)...)
	return updated, completedTransitionContextError(ctx, change, machine)
}

func (s transitionService) markRuntimeCleaning(ctx context.Context, change transitionChange, machine domain.Machine) (domain.Machine, error) {
	if machine.Runtime == nil {
		return domain.Machine{}, invalidMachineOperation(change)
	}
	if machine.Runtime.Phase == domain.RuntimeCleaning {
		return machine, nil
	}
	updated, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootCleaning, ExpectedState: change.target.CurrentState,
			Generation: machine.Runtime.Generation, Operation: operationLabel(change.operation)})
	})
	if err == nil {
		return updated, nil
	}
	observed, observeErr := s.Store.Resolve(ctx, machine.ID)
	if observeErr == nil && observed.Runtime != nil && observed.Runtime.Generation == machine.Runtime.Generation && observed.Runtime.Phase == domain.RuntimeCleaning {
		return observed, nil
	}
	return domain.Machine{}, diagnostic.WithRelated(err, observeErr)
}

func runtimeLogArguments(machine domain.Machine) []any {
	arguments := []any{"machine", machine.Name, "machine_id", machine.ID, "saved_state", machine.State}
	if machine.Runtime == nil {
		return append(arguments, "runtime_present", false)
	}
	arguments = append(arguments, "runtime_present", true, "runtime_generation", machine.Runtime.Generation, "runtime_phase", machine.Runtime.Phase, "pid_file", machine.Runtime.PIDFile)
	return append(arguments, logging.ProcessIdentity("runtime", machine.Runtime.PID, machine.Runtime.ProcessStartTime, machine.Runtime.HostBootID)...)
}

func runtimeAttachment(runtime *domain.Runtime) domain.NetworkAttachment {
	attachment := domain.NetworkAttachment{NamespacePID: runtime.NamespacePID}
	for _, nic := range runtime.NICs {
		attachment.NICs = append(attachment.NICs, domain.NICAttachment{NetworkID: nic.NetworkID, Tap: nic.Tap, NamespacePID: nic.NamespacePID})
	}
	return attachment
}

func (s transitionService) executeFreeze(ctx context.Context, change transitionChange, machine domain.Machine) (domain.Machine, error) {
	controlCtx, cancelControl := context.WithTimeout(ctx, s.config().RuntimeControlTimeout)
	controlErr := s.Backend.Freeze(controlCtx, machine)
	cancelControl()
	if err := s.phaseTimeout(ctx, controlCtx, machine.Name, "runtime control", s.config().RuntimeControlTimeout, controlErr); err != nil {
		return domain.Machine{}, err
	}
	finalizeCtx, cancelFinalize := s.transitionFinalizationContext(ctx)
	defer cancelFinalize()
	updated, err := s.Store.Update(finalizeCtx, machine.ID, func(current *domain.Machine) error {
		if current.State != change.target.CurrentState {
			return stateRace("freeze", current, string(change.target.CurrentState))
		}
		current.State = change.target.ResultState
		if current.DesiredRevision == change.desiredRevision {
			current.DesiredState = change.target.ResultState
		}
		return nil
	})
	if err != nil {
		observed, observeErr := s.Store.Resolve(finalizeCtx, machine.ID)
		if observeErr == nil && transitionStateApplied(observed, change) {
			return observed, completedTransitionContextError(ctx, change, machine)
		}
		finalizeErr := runtimeDisagreement(machine.Name, "freeze", "running", "frozen", diagnostic.WithRelated(err, observeErr))
		return domain.Machine{}, withContextError(finalizeErr, ctx)
	}
	return updated, completedTransitionContextError(ctx, change, machine)
}

func (s transitionService) executeUnfreeze(ctx context.Context, change transitionChange, machine domain.Machine) (domain.Machine, error) {
	controlCtx, cancelControl := context.WithTimeout(ctx, s.config().RuntimeControlTimeout)
	controlErr := s.Backend.Unfreeze(controlCtx, machine)
	cancelControl()
	if err := s.phaseTimeout(ctx, controlCtx, machine.Name, "runtime control", s.config().RuntimeControlTimeout, controlErr); err != nil {
		return domain.Machine{}, err
	}
	finalizeCtx, cancelFinalize := s.transitionFinalizationContext(ctx)
	defer cancelFinalize()
	updated, err := s.Store.Update(finalizeCtx, machine.ID, func(current *domain.Machine) error {
		if current.State != change.target.CurrentState {
			return stateRace("unfreeze", current, string(change.target.CurrentState))
		}
		current.State = change.target.ResultState
		if current.DesiredRevision == change.desiredRevision {
			current.DesiredState = change.target.ResultState
		}
		return nil
	})
	if err != nil {
		observed, observeErr := s.Store.Resolve(finalizeCtx, machine.ID)
		if observeErr == nil && transitionStateApplied(observed, change) {
			return observed, completedTransitionContextError(ctx, change, machine)
		}
		finalizeErr := runtimeDisagreement(machine.Name, "resume", "frozen", "running", diagnostic.WithRelated(err, observeErr))
		return domain.Machine{}, withContextError(finalizeErr, ctx)
	}
	return updated, completedTransitionContextError(ctx, change, machine)
}

func transitionStateApplied(machine domain.Machine, change transitionChange) bool {
	if machine.State != change.target.ResultState {
		return false
	}
	if change.target.ResultState == domain.MachineStopped {
		return machine.Runtime == nil
	}
	return machine.Runtime != nil
}

func (s transitionService) execute(ctx context.Context, change transitionChange) (domain.Machine, error) {
	if !validTransition(change) || (change.prepareNetwork || change.releaseNetwork) && s.Network == nil {
		return domain.Machine{}, invalidMachineOperation(change)
	}
	machine, err := s.Store.Resolve(ctx, change.target.MachineID)
	if err != nil {
		return domain.Machine{}, err
	}
	if machine.State != change.target.CurrentState {
		return domain.Machine{}, stateRace(operationLabel(change.operation), &machine, string(change.target.CurrentState))
	}
	switch change.operation {
	case operationStart, operationRestart:
		return s.executeStart(ctx, change, machine)
	case operationStop:
		return s.executeStop(ctx, change, machine)
	case operationKill:
		return s.executeKill(ctx, change, machine)
	case operationFreeze:
		return s.executeFreeze(ctx, change, machine)
	case operationUnfreeze:
		return s.executeUnfreeze(ctx, change, machine)
	default:
		return domain.Machine{}, invalidMachineOperation(change)
	}
}

func validTransition(change transitionChange) bool {
	if change.target.MachineID == "" || !stateAllowed(change.operation, change.target.CurrentState) {
		return false
	}
	switch change.operation {
	case operationStart:
		if change.startOptions.RestoreExecution != "" && change.startOptions.LeavePaused {
			return change.target.ResultState == domain.MachineFrozen
		}
		return change.target.ResultState == domain.MachineRunning
	case operationRestart, operationUnfreeze:
		return change.target.ResultState == domain.MachineRunning
	case operationStop, operationKill:
		return change.target.ResultState == domain.MachineStopped
	case operationFreeze:
		return change.target.ResultState == domain.MachineFrozen
	default:
		return false
	}
}

func invalidMachineOperation(change transitionChange) error {
	fields := []diagnostic.Field{}
	if change.operation != "" {
		fields = append(fields, diagnostic.Field{Label: "operation", Value: string(change.operation)})
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine lifecycle operation is unavailable",
		Fields: fields,
	}
}

func runtimeDisagreement(machine, operation, saved, possible string, primary error, related ...error) error {
	related = append(related, ErrRuntimeStateDisagreement)
	return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "machine runtime and saved state may disagree", Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "operation", Value: operation}, {Label: "saved state", Value: saved}, {Label: "possible runtime state", Value: possible}}, Hint: fmt.Sprintf("run 'vm inspect %s' before retrying", machine), Cause: primary, Related: related}
}

func invalid(operation string, machine *domain.Machine, want string) error {
	hint := ""
	summaryOperation := operation
	switch operation {
	case "start":
		summaryOperation = "started"
		if machine.State == domain.MachineFrozen {
			hint = fmt.Sprintf("run 'vm unpause %s' instead", machine.Name)
		}
	case "stop":
		summaryOperation = "stopped"
	case "restart":
		summaryOperation = "restarted"
	case "force stop":
		summaryOperation = "force-stopped"
	case "freeze":
		summaryOperation = "frozen"
		hint = fmt.Sprintf("run 'vm start %s' first", machine.Name)
	case "unfreeze":
		summaryOperation = "unfrozen"
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine cannot be " + summaryOperation,
		Fields: []diagnostic.Field{
			{Label: "machine", Value: machine.Name},
			{Label: "current state", Value: string(machine.State)},
			{Label: "required state", Value: want},
		},
		Hint: hint, Cause: ErrInvalidState,
	}
}

func stateRace(operation string, machine *domain.Machine, expected string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine state changed during " + operation,
		Fields: []diagnostic.Field{
			{Label: "machine", Value: machine.Name},
			{Label: "expected state", Value: expected},
			{Label: "observed state", Value: string(machine.State)},
		},
		Hint: "inspect the machine and retry", Cause: ErrInvalidState,
	}
}

// runtimeStartOptions derives attachment grants from the owning state catalog for
// both new launches and recovery of an already-created, paused runtime.
func (s transitionService) runtimeStartOptions(ctx context.Context, machine domain.Machine, options backend.StartOptions) (backend.StartOptions, error) {
	options.DeviceFilesystems = nil
	options.DeviceStateDirectory = s.StateDirectory
	options.BootMedia = nil
	options.TPM = nil
	if machine.TPM {
		tpm, err := machineTPMOptions(s.StateDirectory, machine.ID)
		if err != nil {
			return backend.StartOptions{}, err
		}
		options.TPM = &tpm
	}
	if machine.BootIntent != nil && machine.BootIntent.Option.Media != nil {
		store, ok := s.Store.(media.Store)
		if !ok {
			return backend.StartOptions{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "media boot storage is unavailable"}
		}
		attached, err := media.NewService(store).ResolveBoot(ctx, machine.ID, *machine.BootIntent.Option.Media)
		if err != nil {
			return backend.StartOptions{}, err
		}
		options.BootMedia = &attached
	}
	for _, attached := range machine.Devices {
		if !attached.Descriptor.Filesystem || attached.Descriptor.Ports[attached.Port].Chip {
			continue
		}
		directory, err := devicefs.Path(s.StateDirectory, attached.DeviceID)
		if err != nil {
			return backend.StartOptions{}, err
		}
		if !attached.Descriptor.Filesystem {
			continue
		}
		if options.DeviceFilesystems == nil {
			options.DeviceFilesystems = make(map[string]string)
		}
		options.DeviceFilesystems[attached.DeviceID] = directory
	}
	return options, nil
}

// machineTPMDirectories are the TPM state directory in machine storage and the
// staging directory the QEMU client manufactures a new TPM in.
var machineTPMDirectories = []string{"tpm", "tpm.manufacturing"}

// machineTPMOptions keeps a machine's TPM state in its storage directory, so
// destroying the machine destroys its TPM identity, and places the
// manufacturer CA at the state root so all machines share one issuer.
func machineTPMOptions(stateDir, machineID string) (backend.TPMOptions, error) {
	storage, err := destructionStoragePath(stateDir, machineID)
	if err != nil {
		return backend.TPMOptions{}, err
	}
	return backend.TPMOptions{
		StateDirectory:                filepath.Join(storage, machineTPMDirectories[0]),
		CertificateAuthorityDirectory: filepath.Join(filepath.Clean(stateDir), "tpm-ca"),
	}, nil
}

func StageBoundTPMClear(stateDir string, target domain.Machine) error {
	if !target.TPM {
		return fmt.Errorf("bound machine has no TPM")
	}
	options, err := machineTPMOptions(stateDir, target.ID)
	if err != nil {
		return err
	}
	return tpmclear.StageClear(options.StateDirectory)
}
