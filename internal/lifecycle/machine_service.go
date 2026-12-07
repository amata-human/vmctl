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
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

// MachineService is the application boundary for machine mutations. Domain
// machines remain passive snapshots; this service owns resolution, execution,
// recovery, and resource-specific lifecycle operations.
type MachineService struct {
	store        MachineServiceStore
	creation     creationService
	cloning      cloneService
	transitions  transitionService
	publications publicationService
	destruction  destructionService
	attachments  attachmentService
}

type MachineServiceStore interface {
	RecoveryStore
	RequestForceStop(context.Context, string, string) (string, error)
	FinishForceStop(context.Context, string, string) error
	WakeShutdown(string)
	UpdatePowerIntent(context.Context, string, string, func(*domain.Machine) error) (domain.Machine, error)
	CreationStore
	CloneStore
	PublicationStore
	DestructionStore
	ClaimMachineOperation(context.Context, string) (func() error, error)
	PowerOperation(context.Context, string) (domain.PowerOperation, error)
	FailPowerOperation(context.Context, string, string, string, domain.PowerAction, string) error
	FailPowerRestart(context.Context, string, string, string, domain.PowerAction, string) error
}

type machineOperationTryClaimer interface {
	TryClaimMachineOperation(context.Context, string) (func() error, bool, error)
}

type machineControlContextStore interface {
	MachineControlContext(context.Context, string, bool) (context.Context, func(), error)
	MachineControlClaimed(context.Context)
	MachineControlNeedsCleanup(context.Context) bool
}

// MachineDependencies is the complete construction-time lifecycle policy.
// The same value is used for foreground, device, BMC and recovery entry points.
type MachineDependencies struct {
	Store       MachineServiceStore
	Disk        MachineDisk
	Backend     backend.VM
	Network     network.Manager
	Config      vmdconfig.VMDConfig
	BeforeStart func(context.Context, domain.Machine) error
	Media       MediaCleaner
}

func NewMachineService(store MachineServiceStore, disk MachineDisk, runtime backend.VM, networks network.Manager, configs ...vmdconfig.VMDConfig) MachineService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return NewMachineServiceWithDependencies(MachineDependencies{Store: store, Disk: disk, Backend: runtime, Network: networks, Config: config})
}

func NewMachineServiceWithDependencies(deps MachineDependencies) MachineService {
	store, disk, runtime, networks := deps.Store, deps.Disk, deps.Backend, deps.Network
	config := deps.Config
	if config == (vmdconfig.VMDConfig{}) {
		config = vmdconfig.Default()
	}
	transitions := transitionService{Store: store, StateDirectory: store.Dir(), Backend: runtime, Network: networks, Config: config, BeforeStart: deps.BeforeStart}
	publisher, _ := runtime.(backend.PortPublisher)
	attacher, _ := runtime.(backend.NetworkAttacher)
	links, _ := runtime.(backend.NetworkLinkSetter)
	attachmentObserver, _ := runtime.(backend.NetworkAttachmentObserver)
	attachmentCleaner, _ := runtime.(backend.NetworkAttachmentCleaner)
	nicManager, _ := networks.(network.NICManager)
	nicObserver, _ := networks.(network.NICObserver)
	publications := publicationService{Store: store, Runtime: publisher}
	return MachineService{
		store:        store,
		creation:     newCreationService(store, disk, transitions),
		cloning:      newCloneService(store, disk),
		transitions:  transitions,
		publications: publications,
		destruction: destructionService{
			Store: store, Transitions: transitions, Publications: publications, Media: deps.Media,
		},
		attachments: attachmentService{Store: store, Runtime: attacher, Observer: attachmentObserver, Cleaner: attachmentCleaner, Networks: nicManager, NetworkObserver: nicObserver, Links: links},
	}
}

func (s MachineService) ReconcileNetworkAttachments(ctx context.Context, target string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.attachments.Reconcile(ctx, machineID)
	})
}

func (s MachineService) AttachNetwork(ctx context.Context, target string, nic domain.MachineNIC) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.attachments.Attach(ctx, machineID, nic)
	})
}

// AttachStackNetwork executes one stack-up-planned live attachment. Stack
// ownership is explicit so this path cannot weaken the imperative attachment
// boundary for stack-managed machines.
func (s MachineService) AttachStackNetwork(ctx context.Context, target, stack string, nic domain.MachineNIC) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.attachments.AttachStack(ctx, machineID, stack, nic)
	})
}

// UpdateStackNetworks replaces the desired NIC set of a stopped stack-owned
// machine after stack-up has planned and authorized the complete delta.
func (s MachineService) UpdateStackNetworks(ctx context.Context, target, stack string, expected, desired []domain.MachineNIC) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.attachments.UpdateStack(ctx, machineID, stack, expected, desired)
	})
}

func (s MachineService) DetachNetwork(ctx context.Context, target, networkID string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.attachments.Detach(ctx, machineID, networkID)
	})
}

func (s MachineService) Clone(ctx context.Context, request CloneRequest) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, request.Source, func(machineID string) (domain.Machine, error) {
		request.Source = machineID
		change, err := s.cloning.prepare(ctx, request)
		if err != nil {
			return domain.Machine{}, err
		}
		return s.cloning.execute(ctx, change)
	})
}

func (s MachineService) Create(ctx context.Context, request CreationRequest) (domain.Machine, error) {
	if err := s.creation.validateRequest(request); err != nil {
		return domain.Machine{}, err
	}
	if pinner, ok := s.transitions.Backend.(interface {
		PinMachine(context.Context, domain.Machine) (domain.Machine, error)
	}); ok {
		var err error
		request.Machine, err = pinner.PinMachine(ctx, request.Machine)
		if err != nil {
			return domain.Machine{}, err
		}
	}
	return withMachineOperationClaim(ctx, s.store, request.Machine.ID, func(string) (domain.Machine, error) {
		change, err := s.creation.prepare(ctx, request)
		if err != nil {
			return domain.Machine{}, err
		}
		return s.creation.execute(ctx, change, request)
	})
}

func (s MachineService) Start(ctx context.Context, target string, options ...backend.StartOptions) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.start(ctx, machineID, options...)
	})
}

func (s MachineService) start(ctx context.Context, target string, options ...backend.StartOptions) (domain.Machine, error) {
	machine, err := s.acceptStart(ctx, target, "", options...)
	if err != nil {
		return domain.Machine{}, err
	}
	return s.resumeRestart(ctx, machine.ID)
}

// RequestStart returns after durable acceptance, before any runtime effects.
func (s MachineService) RequestStart(ctx context.Context, target, operationID string, options ...backend.StartOptions) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(id string) (domain.Machine, error) { return s.acceptStart(ctx, id, operationID, options...) })
}

func (s MachineService) acceptStart(ctx context.Context, target, operationID string, options ...backend.StartOptions) (domain.Machine, error) {
	machine, err := s.transitions.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	if operationID != "" {
		operation, err := s.store.PowerOperation(ctx, operationID)
		if err != nil {
			return domain.Machine{}, err
		}
		if !operation.Status.Active() || operation.TargetMachineID != machine.ID {
			return domain.Machine{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "power operation is no longer active"}
		}
	}
	if machine.BootIntent != nil {
		if operationID != "" && machine.BootIntent.PowerOperationID != operationID {
			return s.transitions.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
				return applyBoot(current, bootEvent{Kind: bootIntentJoined, IntentID: machine.BootIntent.ID,
					OperationID: operationID, Operation: "join boot"})
			})
		}
		return machine, nil
	}
	change, err := s.transitions.prepareStart(ctx, target, options...)
	if err != nil {
		return domain.Machine{}, err
	}
	id, err := identifier.NewCompact()
	if err != nil {
		return domain.Machine{}, err
	}
	return s.transitions.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootAcceptStart, IntentID: id,
			OperationID: operationID, Accelerator: change.startOptions.Accelerator})
	})
}

func (s MachineService) Stop(ctx context.Context, target string) (domain.Machine, error) {
	return s.stopForPowerOperation(ctx, target, "")
}

func (s MachineService) stopForPowerOperation(ctx context.Context, target, owner string) (domain.Machine, error) {
	return s.withMachineControl(ctx, target, false, func(ctx context.Context, id string) (domain.Machine, error) {
		var machine domain.Machine
		var err error
		if owner != "" {
			machine, err = s.store.UpdatePowerIntent(ctx, id, owner, func(m *domain.Machine) error {
				m.DesiredState = domain.MachineStopped
				return applyBoot(m, bootEvent{Kind: bootIntentCancelled})
			})
		} else {
			machine, err = s.clearRestartIntent(ctx, id, false)
		}
		if err != nil {
			return domain.Machine{}, err
		}
		if machine.State == domain.MachineStopped {
			if machine.Runtime == nil {
				return machine, nil
			}
			return s.kill(ctx, id)
		}
		return s.stop(ctx, id)
	})
}

func (s MachineService) stop(ctx context.Context, target string) (domain.Machine, error) {
	change, err := s.transitions.prepareStop(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	return s.transitions.execute(ctx, change)
}

// Restart applies the requested shutdown policy and then starts the same
// machine. It is the synchronous lifecycle operation used by the CLI.
func (s MachineService) Restart(ctx context.Context, target string, force bool) (domain.Machine, error) {
	return s.withMachineControl(ctx, target, force, func(ctx context.Context, machineID string) (_ domain.Machine, returnErr error) {
		if _, err := s.beginRestart(ctx, machineID, force); err != nil {
			return domain.Machine{}, err
		}
		return s.resumeRestart(ctx, machineID)
	})
}

// RequestRestart durably records restart intent without stopping the current
// runtime. Daemon-owned callers use this as the acknowledgement boundary and
// ask background reconciliation to execute the saved restart afterward.
func (s MachineService) RequestRestart(ctx context.Context, target string, force bool) (domain.Machine, error) {
	return s.RequestRestartForRuntime(ctx, target, force, "")
}

// RequestRestartForRuntime reserves a restart only while the original runtime
// still owns the machine. Checking under its claim makes recovery replay-safe.
func (s MachineService) RequestRestartForRuntime(ctx context.Context, target string, force bool, generation string) (domain.Machine, error) {
	return s.RequestPowerRestart(ctx, target, force, generation, "")
}

// RequestPowerRestart associates BMC-owned intent with its durable operation.
func (s MachineService) RequestPowerRestart(ctx context.Context, target string, force bool, generation, operationID string) (domain.Machine, error) {
	if force && operationID != "" {
		m, err := s.acceptForcedPowerRestart(ctx, target, generation, operationID)
		if err == nil && m.BootIntent != nil && m.BootIntent.Force && m.BootIntent.PowerOperationID == operationID {
			s.store.WakeShutdown(m.ID)
		}
		return m, err
	}
	if force {
		return s.withMachineControl(ctx, target, true, func(ctx context.Context, machineID string) (domain.Machine, error) {
			return s.beginRestartForRuntime(ctx, machineID, true, generation, operationID)
		})
	}
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.beginRestartForRuntime(ctx, machineID, force, generation, operationID)
	})
}

// ReconcileRestart resumes a restart using only its durable database intent
// and observed runtime state. It is the daemon-recovery entry point; callers
// do not need to remember or replay the original restart request.
func (s MachineService) ReconcileRestart(ctx context.Context, target string) (domain.Machine, error) {
	// Recovery must remain interruptible by a foreground force request, even
	// when it starts after that request has begun waiting for the claim.
	return s.withMachineControlContext(ctx, target, false, func(controlCtx context.Context, machineID string) (domain.Machine, error) {
		machine, err := withExistingMachineReconciliationClaim(controlCtx, s.store, machineID, func(machineID string) (domain.Machine, error) {
			return s.resumeRestart(controlCtx, machineID)
		})
		if isRecoveryCancellation(err) && errors.Is(context.Cause(controlCtx), invocation.ErrOperationPreempted) && ctx.Err() == nil {
			// The force owner will reconcile the saved intent. Yield without
			// failing unrelated commands that recover the catalog before use.
			return s.store.Resolve(ctx, machineID)
		}
		return machine, err
	})
}

func (s MachineService) beginRestart(ctx context.Context, target string, force bool) (domain.Machine, error) {
	return s.beginRestartForRuntime(ctx, target, force, "", "")
}

func (s MachineService) beginRestartForRuntime(ctx context.Context, target string, force bool, expectedGeneration, operationID string) (domain.Machine, error) {
	update := s.transitions.Store.Update
	if operationID != "" {
		update = func(ctx context.Context, id string, change func(*domain.Machine) error) (domain.Machine, error) {
			return s.store.UpdatePowerIntent(ctx, id, operationID, change)
		}
	}
	machine, err := s.transitions.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	// A replacement generation prevents starting another reboot, but it must
	// not suppress a forced-policy upgrade of this operation's existing intent
	// while that replacement is still booting.
	ownedRestart := operationID != "" && machine.BootIntent != nil && machine.BootIntent.PowerOperationID == operationID
	if expectedGeneration != "" && machine.Runtime != nil && machine.Runtime.Generation != expectedGeneration && !ownedRestart {
		return machine, nil
	}
	if machine.BootIntent != nil {
		if (force && !machine.BootIntent.Force) || (operationID != "" && machine.BootIntent.PowerOperationID != operationID) {
			return update(ctx, machine.ID, func(current *domain.Machine) error {
				return applyBoot(current, bootEvent{Kind: bootIntentJoined, IntentID: machine.BootIntent.ID,
					OperationID: operationID, Force: force, Operation: "force restart"})
			})
		}
		return machine, nil
	}
	if machine.Runtime == nil || (machine.Runtime.Phase != domain.RuntimeRunning && !(force && machine.Runtime.Phase == domain.RuntimeCleaning)) ||
		(machine.State != domain.MachineRunning && machine.State != domain.MachineFrozen) {
		return domain.Machine{}, invalid("restart", &machine, "running or frozen with a running runtime")
	}
	logging.Debug(ctx, "machine runtime restart entered", append(runtimeLogArguments(machine), "forced", force)...)
	options, err := normalizedStartOptions(backend.StartOptions{Accelerator: machine.Runtime.Accelerator})
	if err != nil {
		return domain.Machine{}, err
	}
	generation := machine.Runtime.Generation
	phase := machine.Runtime.Phase
	state := machine.State
	intentID, err := identifier.NewCompact()
	if err != nil {
		return domain.Machine{}, err
	}
	prepared, err := update(ctx, machine.ID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootAcceptRestart, IntentID: intentID,
			ExpectedState: state, ExpectedRuntime: &domain.Runtime{Generation: generation, Phase: phase},
			OperationID: operationID, Force: force, Accelerator: options.Accelerator})
	})
	if err == nil {
		return prepared, nil
	}
	observed, observeErr := s.transitions.Store.Resolve(context.WithoutCancel(ctx), machine.ID)
	if observeErr == nil && observed.BootIntent != nil && observed.BootIntent.ID == intentID {
		return observed, nil
	}
	return domain.Machine{}, diagnostic.WithRelated(err, observeErr)
}

func (s MachineService) resumeRestart(ctx context.Context, target string) (domain.Machine, error) {
	machine, err := s.transitions.Store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	decision, err := stepBoot(machine, bootEvent{Kind: bootContinue})
	if err != nil {
		return domain.Machine{}, err
	}
	if decision.Action == bootDone {
		return machine, nil
	}
	if decision.Action == bootShutdown {
		machine, err = s.shutdownRestartRuntime(ctx, machine)
		if err != nil {
			return domain.Machine{}, err
		}
	}

	if machine.BootIntent == nil {
		return machine, nil
	}
	restarted, err := s.resumeRestartStart(ctx, machine)
	if err == nil && restarted.BootIntent == nil {
		logging.Debug(ctx, "machine runtime restart completed", append(runtimeLogArguments(restarted), "forced", machine.BootIntent.Force)...)
	}
	return restarted, err
}

func (s MachineService) shutdownRestartRuntime(ctx context.Context, machine domain.Machine) (_ domain.Machine, returnErr error) {
	restart := machine.BootIntent
	if restart == nil || machine.Runtime == nil {
		return domain.Machine{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "durable machine restart lost its current runtime",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "retry machine reconciliation after inspecting the saved runtime",
		}
	}
	op := operationStop
	if restart.Force {
		op = operationKill
	}
	change := newTransition(op, machine, domain.MachineStopped)
	change.releaseNetwork = s.transitions.Network != nil
	change.resumeBeforeStop = machine.State == domain.MachineFrozen && !restart.Force
	resumed := false
	defer func() {
		if !resumed || (!errors.Is(context.Cause(ctx), invocation.ErrClientDisconnected) && !errors.Is(context.Cause(ctx), invocation.ErrOperationPreempted)) {
			return
		}
		finalizeCtx, cancel := s.transitions.transitionFinalizationContext(ctx)
		defer cancel()
		_, finalizeErr := s.transitions.relinquishShutdown(finalizeCtx, machine, true)
		if returnErr == nil {
			returnErr = ctx.Err()
		}
		returnErr = diagnostic.WithRelated(returnErr, finalizeErr)
	}()
	if machine.Runtime.Phase != domain.RuntimeCleaning {
		var err error
		machine, err = s.transitions.markRuntimeCleaning(ctx, change, machine)
		if err != nil {
			return domain.Machine{}, err
		}
	}

	shutdownComplete := false
	if observer, ok := s.transitions.Backend.(interface {
		RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error)
	}); ok {
		_, alive, observeErr := observer.RuntimeIdentity(ctx, machine)
		if observeErr != nil {
			return domain.Machine{}, observeErr
		}
		shutdownComplete = !alive
	}
	var shutdownErr error
	if !shutdownComplete {
		if change.resumeBeforeStop {
			if err := s.transitions.Backend.Unfreeze(ctx, machine); err != nil {
				return domain.Machine{}, err
			}
			resumed = true
		}
		timeout := s.transitions.config().GracefulShutdownTimeout
		if restart.Force {
			timeout = s.transitions.config().ForcedShutdownTimeout
		}
		deadline := time.Now().Add(timeout)
		shutdownCtx, cancelShutdown := context.WithDeadline(ctx, deadline)
		if restart.Force {
			shutdownErr = s.transitions.Backend.Kill(shutdownCtx, machine)
		} else {
			shutdownErr = s.transitions.gracefulShutdown(shutdownCtx, machine)
		}
		cancelShutdown()
	}

	finalizeCtx, cancelFinalize := s.transitions.transitionFinalizationContext(ctx)
	defer cancelFinalize()
	if shutdownErr != nil {
		observer, ok := s.transitions.Backend.(interface {
			RuntimeIdentity(context.Context, domain.Machine) (domain.ProcessIdentity, bool, error)
		})
		if !ok {
			return domain.Machine{}, shutdownErr
		}
		_, alive, observeErr := observer.RuntimeIdentity(finalizeCtx, machine)
		if observeErr != nil || alive {
			return domain.Machine{}, diagnostic.WithRelated(shutdownErr, observeErr)
		}
	}
	if change.releaseNetwork {
		if err := s.transitions.Network.Release(finalizeCtx, runtimeAttachment(machine.Runtime)); err != nil {
			return domain.Machine{}, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "restarting machine networking could not be released",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: machine.Runtime.Generation}}, Cause: err,
			}
		}
	}
	generation := machine.Runtime.Generation
	stopped, err := s.transitions.Store.Update(finalizeCtx, machine.ID, func(current *domain.Machine) error {
		if current.ForceStopID != "" && current.BootIntent == nil {
			return applyBoot(current, bootEvent{Kind: bootStopped, ExpectedState: machine.State, Generation: generation, Operation: "force stop"})
		}
		intentID := restart.ID
		// The observed exit still belongs to this generation if force took
		// ownership while shutdown was in flight. Continue with its fresh intent.
		if current.BootIntent != nil && current.BootIntent.Force && current.BootIntent.OriginalGeneration == generation {
			intentID = current.BootIntent.ID
		}
		return applyBoot(current, bootEvent{Kind: bootOriginalStopped, IntentID: intentID, Generation: generation})
	})
	if err != nil {
		observed, observeErr := s.transitions.Store.Resolve(finalizeCtx, machine.ID)
		if observeErr == nil && observed.BootIntent != nil && observed.State == domain.MachineStopped && observed.Runtime == nil {
			return observed, shutdownErr
		}
		return domain.Machine{}, diagnostic.WithRelated(err, observeErr, shutdownErr)
	}
	if shutdownErr != nil {
		return domain.Machine{}, shutdownErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return domain.Machine{}, ctxErr
	}
	return stopped, nil
}

func (s MachineService) resumeRestartStart(ctx context.Context, machine domain.Machine) (domain.Machine, error) {
	decision, err := stepBoot(machine, bootEvent{Kind: bootContinue})
	if err != nil {
		return domain.Machine{}, err
	}
	if decision.Action == bootDone {
		return machine, nil
	}
	if decision.Action == bootObserve {
		recovered, complete, err := s.recoverRestartRuntime(ctx, machine)
		if err != nil || complete {
			return recovered, err
		}
		machine = recovered
	} else if decision.Action != bootPrepare {
		return domain.Machine{}, invalidBootEvent("boot launch requires preparation or runtime observation")
	}
	change, err := s.transitions.prepareStart(ctx, machine.ID, backend.StartOptions{Accelerator: machine.BootIntent.Accelerator})
	if err != nil {
		return domain.Machine{}, err
	}
	change.operation = operationRestart
	return s.transitions.execute(ctx, change)
}

func (s MachineService) recoverRestartRuntime(ctx context.Context, machine domain.Machine) (domain.Machine, bool, error) {
	observer, ok := s.transitions.Backend.(backend.BootRecovery)
	if !ok {
		return domain.Machine{}, false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "accepted boot execution cannot be inspected", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}}
	}
	observation, err := observer.ObserveBoot(ctx, machine)
	if err != nil {
		return domain.Machine{}, false, err
	}
	generation, intentID := machine.Runtime.Generation, machine.BootIntent.ID
	logging.Debug(ctx, "accepted boot observed", "machine_id", machine.ID, "operation_id", machine.BootIntent.PowerOperationID, "boot_intent_id", intentID, "runtime_generation", generation, "execution_state", observation.State)
	decision, err := stepBoot(machine, bootEvent{Kind: bootRuntimeObserved, Observation: observation})
	if err != nil {
		return domain.Machine{}, false, err
	}
	machine = decision.Machine
	if decision.Action == bootResume {
		options, err := s.transitions.runtimeStartOptions(ctx, machine, backend.StartOptions{})
		if err != nil {
			return domain.Machine{}, false, err
		}
		if err := observer.ResumeBoot(ctx, machine, options, func(gateCtx context.Context) error {
			return s.transitions.checkBootIntent(gateCtx, machine, intentID)
		}); err != nil {
			return domain.Machine{}, false, err
		}
		observation, err = observer.ObserveBoot(ctx, machine)
		if err != nil {
			return domain.Machine{}, false, err
		}
		if observation.State != backend.BootExecuting {
			return domain.Machine{}, false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "accepted boot has not begun executing"}
		}
		decision, err = stepBoot(machine, bootEvent{Kind: bootRuntimeObserved, Observation: observation})
		if err != nil {
			return domain.Machine{}, false, err
		}
		machine = decision.Machine
	}
	if decision.Action == bootCommit {
		running, err := s.transitions.Store.CompleteBoot(ctx, machine.ID, intentID, func(current *domain.Machine) error {
			return applyBoot(current, bootEvent{Kind: bootExecutionCommitted, IntentID: intentID,
				Generation: generation, ExpectedState: domain.MachineStopped,
				Runtime: machine.Runtime, At: s.transitions.now().UTC(), Recovered: true})
		})
		if err == nil {
			return running, true, nil
		}
		observed, observeErr := s.transitions.Store.Resolve(context.WithoutCancel(ctx), machine.ID)
		if observeErr == nil && observed.BootIntent == nil && observed.State == domain.MachineRunning && observed.Runtime != nil && observed.Runtime.Generation == generation {
			return observed, true, nil
		}
		return domain.Machine{}, false, diagnostic.WithRelated(err, observeErr)
	}
	if decision.Action != bootRelease {
		return domain.Machine{}, false, invalidBootEvent("boot recovery did not select completion or cleanup")
	}
	if s.transitions.Network != nil {
		if err := s.transitions.Network.Release(ctx, runtimeAttachment(machine.Runtime)); err != nil {
			return domain.Machine{}, false, err
		}
	}
	cleared, err := s.transitions.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		return applyBoot(current, bootEvent{Kind: bootAbsentCleared, IntentID: intentID, Generation: generation})
	})
	return cleared, false, err
}

// Kill forcibly stops a machine through the machine-specific lifecycle
// capability without expanding a cross-resource service interface.
func (s MachineService) Kill(ctx context.Context, target string) (domain.Machine, error) {
	return s.withMachineControl(ctx, target, true, func(ctx context.Context, machineID string) (domain.Machine, error) {
		machine, err := s.transitions.Store.Resolve(ctx, machineID)
		if err != nil {
			return domain.Machine{}, err
		}
		if machine.BootIntent != nil || machine.DesiredState != domain.MachineStopped {
			machine, err = s.clearRestartIntent(ctx, machineID, false)
			if err != nil {
				return domain.Machine{}, err
			}
		}
		if machine.Runtime == nil {
			if err := s.discoverForCleanup(ctx, machineID, true); err != nil {
				return domain.Machine{}, err
			}
		}
		machine, err = s.transitions.Store.Resolve(ctx, machineID)
		if err != nil {
			return domain.Machine{}, err
		}
		if machine.State == domain.MachineStopped && machine.Runtime == nil {
			return machine, nil
		}
		return s.kill(ctx, machineID)
	})
}

func (s MachineService) kill(ctx context.Context, target string) (domain.Machine, error) {
	change, err := s.transitions.prepareKill(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	return s.transitions.execute(ctx, change)
}

func (s MachineService) Freeze(ctx context.Context, target string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.freeze(ctx, machineID)
	})
}

func (s MachineService) freeze(ctx context.Context, target string) (domain.Machine, error) {
	change, err := s.transitions.prepareFreeze(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	return s.transitions.execute(ctx, change)
}

func (s MachineService) Unfreeze(ctx context.Context, target string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.unfreeze(ctx, machineID)
	})
}

func (s MachineService) unfreeze(ctx context.Context, target string) (domain.Machine, error) {
	change, err := s.transitions.prepareUnfreeze(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	return s.transitions.execute(ctx, change)
}

func (s MachineService) Publish(ctx context.Context, target string, publication domain.PortPublication) (PublicationResult, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (PublicationResult, error) {
		change, err := s.publications.preparePublish(ctx, machineID, publication)
		if err != nil {
			return PublicationResult{}, err
		}
		return s.publications.execute(ctx, change)
	})
}

func (s MachineService) Unpublish(ctx context.Context, listener domain.PublicationEndpoint) (PublicationResult, error) {
	change, err := s.publications.prepareUnpublish(ctx, listener)
	if err != nil {
		return PublicationResult{}, err
	}
	claimedMachineID := change.snapshot.MachineID
	return withMachineOperationClaim(ctx, s.store, claimedMachineID, func(string) (PublicationResult, error) {
		current, err := s.publications.prepareUnpublish(ctx, listener)
		if err != nil {
			return PublicationResult{}, err
		}
		if current.snapshot.MachineID != claimedMachineID {
			return PublicationResult{}, publicationChanged(current, "host port owner changed while waiting for the machine operation claim")
		}
		return s.publications.execute(ctx, current)
	})
}

func (s MachineService) ListPublications(ctx context.Context, target string) ([]PublicationResult, error) {
	return s.publications.List(ctx, target)
}

func (s MachineService) ClearPublications(ctx context.Context, target string) (domain.Machine, error) {
	return withExistingMachineOperationClaim(ctx, s.store, target, func(machineID string) (domain.Machine, error) {
		return s.publications.Clear(ctx, machineID)
	})
}

func (s MachineService) Destroy(ctx context.Context, request DestructionRequest) (domain.Machine, error) {
	return s.withMachineControl(ctx, request.Target, request.Force, func(ctx context.Context, machineID string) (domain.Machine, error) {
		request.Target = machineID
		// Discover under the deletion claim, even when saved state says stopped.
		// Force cancellation preserves runtime locators for identity-checked cleanup.
		if request.Force {
			machine, err := s.transitions.Store.Resolve(ctx, machineID)
			if err != nil {
				return domain.Machine{}, err
			}
			if machine.Stack != "" && !request.AllowStackManaged {
				return domain.Machine{}, managedMachineError(machine)
			}
			if _, err := s.clearRestartIntent(ctx, machineID, false); err != nil {
				return domain.Machine{}, err
			}
		}
		if err := s.discoverForCleanup(ctx, machineID, request.Force); err != nil {
			return domain.Machine{}, err
		}
		change, err := s.destruction.prepare(ctx, request)
		if err != nil {
			return domain.Machine{}, err
		}
		return s.destruction.execute(ctx, change)
	})
}

func withExistingMachineOperationClaim[T any](ctx context.Context, store MachineServiceStore, target string, operation func(string) (T, error)) (T, error) {
	if store == nil {
		return operation(target)
	}
	machine, err := store.Resolve(ctx, target)
	if err != nil {
		var zero T
		return zero, err
	}
	return withMachineOperationClaim(ctx, store, machine.ID, operation)
}

func withExistingMachineReconciliationClaim(ctx context.Context, store MachineServiceStore, target string, operation func(string) (domain.Machine, error)) (_ domain.Machine, returnErr error) {
	if store == nil {
		return operation(target)
	}
	machine, err := store.Resolve(ctx, target)
	if err != nil {
		return domain.Machine{}, err
	}
	if machineClaimHeld(ctx, machine.ID) {
		return operation(machine.ID)
	}
	tryClaimer, ok := store.(machineOperationTryClaimer)
	if !ok {
		return withMachineOperationClaim(ctx, store, machine.ID, operation)
	}
	release, acquired, err := tryClaimer.TryClaimMachineOperation(ctx, machine.ID)
	if err != nil {
		return domain.Machine{}, err
	}
	if !acquired {
		logging.Debug(ctx, "machine restart reconciliation skipped active operation", "machine_id", machine.ID)
		return machine, nil
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			if returnErr == nil {
				returnErr = releaseErr
			} else {
				returnErr = diagnostic.WithRelated(returnErr, releaseErr)
			}
		}
	}()
	return operation(machine.ID)
}

func withMachineOperationClaim[T any](ctx context.Context, store MachineServiceStore, machineID string, operation func(string) (T, error)) (_ T, returnErr error) {
	if machineClaimHeld(ctx, machineID) {
		return operation(machineID)
	}
	if store == nil {
		return operation(machineID)
	}
	release, err := store.ClaimMachineOperation(ctx, machineID)
	if err != nil {
		var zero T
		return zero, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			if returnErr == nil {
				returnErr = releaseErr
			} else {
				returnErr = diagnostic.WithRelated(returnErr, releaseErr)
			}
		}
	}()
	return operation(machineID)
}
