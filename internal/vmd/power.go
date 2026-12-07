// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	clientvsock "github.com/NVIDIA/vmctl/internal/clients/vsock"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

const (
	BMCPowerPort                  uint32 = 4051
	maximumBMCRequest                    = 4 << 10
	powerOperationProtocolVersion        = 2
)

type PowerServer interface {
	Serve(context.Context) error
}

type PowerListener interface {
	Accept() (clientvsock.Conn, error)
	Close() error
}

type PowerListenerFactory func(uint32) (PowerListener, error)

type PowerRequestBroker interface {
	State(context.Context, uint32) (string, error)
	Apply(context.Context, uint32, string) (string, error)
	BootDevice(context.Context, uint32) (string, error)
	SetBootDevice(context.Context, uint32, string) (string, error)
}

type powerRequest struct {
	OneTimeBootOption *oneTimeBootOption `json:"one_time_boot_option,omitempty"`
	Version           int                `json:"version,omitempty"`
	MediaID           string             `json:"media_id,omitempty"`
	Operation         string             `json:"operation"`
	OperationID       string             `json:"operation_id,omitempty"`
	Action            string             `json:"action,omitempty"`
	BootDevice        string             `json:"boot_device,omitempty"`
}

type powerResponse struct {
	TPMClearPending bool                   `json:"tpm_clear_pending,omitempty"`
	Version         int                    `json:"version,omitempty"`
	Selection       *bootSelectionResponse `json:"selection,omitempty"`
	PowerState      string                 `json:"power_state,omitempty"`
	BootDevice      string                 `json:"boot_device,omitempty"`
	Operation       *domain.PowerOperation `json:"operation,omitempty"`
	Error           string                 `json:"error,omitempty"`
}

type powerOperationBroker interface {
	Query(context.Context, uint32, string) (string, *domain.PowerOperation, error)
}

type PowerService struct {
	Port        uint32
	Listen      PowerListenerFactory
	Broker      PowerRequestBroker
	Deadline    time.Duration
	connections *bmcConnectionLimits
	stateMu     *stateAccess
}

func NewPowerService(registry StateRegistry, executor PowerExecutor, configs ...vmdconfig.VMDConfig) *PowerService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return &PowerService{
		Port: BMCPowerPort,
		Listen: func(port uint32) (PowerListener, error) {
			return clientvsock.Listen(port)
		},
		Broker:   &PowerBroker{Registry: registry, Executor: executor, targetLocks: make(map[string]chan struct{})},
		Deadline: config.RequestTimeout,
	}
}

func (s *PowerService) Serve(ctx context.Context) (returnErr error) {
	if s.Listen == nil || s.Broker == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power service is not configured"}
	}
	if broker, ok := s.Broker.(*PowerBroker); ok {
		defer broker.StopWorkers()
	}
	port := s.Port
	if port == 0 {
		port = BMCPowerPort
	}
	listener, err := s.Listen(port)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, io.ErrClosedPipe) {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	stopAccept := context.AfterFunc(ctx, func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, io.ErrClosedPipe) {
			log.Printf("vm daemon: close BMC power listener after cancellation: %v", closeErr)
		}
	})
	defer stopAccept()
	if broker, ok := s.Broker.(*PowerBroker); ok && broker.Registry != nil {
		recoveryCtx, stopRecovery := context.WithCancel(ctx)
		recoveryDone := make(chan struct{})
		go func() {
			defer close(recoveryDone)
			broker.recoverContinuously(recoveryCtx)
		}()
		defer func() { stopRecovery(); <-recoveryDone }()
	}
	ctx, cancelHandlers := context.WithCancel(ctx)
	var handlers sync.WaitGroup
	defer func() { cancelHandlers(); handlers.Wait() }()
	limits := s.connections
	if limits == nil {
		limits = &bmcConnectionLimits{}
	}
	for {
		connection, err := listener.Accept()
		if err != nil {
			if context.Cause(ctx) != nil || errors.Is(err, io.ErrClosedPipe) {
				return nil
			}
			return err
		}
		release, admissionErr := limits.acquire(connection.PeerCID())
		if admissionErr != nil {
			// Rate-limit the warning before closing the overloaded connection.
			limits.warnRejection(admissionErr)
			if closeErr := connection.Close(); closeErr != nil {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "rejected BMC connection could not be closed", Cause: closeErr}
			}
			continue
		}
		handlers.Add(1)
		go func() {
			defer handlers.Done()
			defer release()
			if err := s.handle(ctx, connection); err != nil {
				log.Printf("vm daemon: BMC power request failed: %v", err)
			}
		}()
	}
}

func (s *PowerService) handle(ctx context.Context, connection clientvsock.Conn) (returnErr error) {
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	stopCancellation := context.AfterFunc(ctx, func() {
		if closeErr := connection.Close(); closeErr != nil {
			log.Printf("vm daemon: close BMC power connection after cancellation: %v", closeErr)
		}
	})
	defer stopCancellation()
	deadline := s.Deadline
	if deadline <= 0 {
		deadline = vmdconfig.Default().RequestTimeout
	}
	if err := connection.SetDeadline(bmcHeaderDeadline(deadline)); err != nil {
		return err
	}
	decoder := json.NewDecoder(io.LimitReader(connection, maximumBMCRequest+1))
	decoder.DisallowUnknownFields()
	var request powerRequest
	if err := decoder.Decode(&request); err != nil {
		return s.respond(connection, powerResponse{Error: "invalid BMC power request"}, err)
	}
	if decoder.InputOffset() > maximumBMCRequest {
		return s.respond(connection, powerResponse{Error: "BMC power request is too large"}, nil)
	}
	if err := connection.SetDeadline(time.Now().Add(deadline)); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power operation deadline could not be set", Cause: err}
	}
	requestCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	if s.stateMu != nil {
		if err := s.stateMu.RLock(requestCtx); err != nil {
			return err
		}
		defer s.stateMu.RUnlock()
	}
	var powerState, bootDevice string
	var err error
	if request.Operation == "query" {
		if request.Version != powerOperationProtocolVersion || request.MediaID != "" ||
			request.Action != "" || request.BootDevice != "" {
			err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power operation query is invalid"}
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		broker, ok := s.Broker.(powerOperationBroker)
		if !ok {
			err = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power operation query is not supported"}
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		var operation *domain.PowerOperation
		powerState, operation, err = broker.Query(requestCtx, connection.PeerCID(), request.OperationID)
		if err != nil {
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		return s.respond(connection, powerResponse{
			Version: powerOperationProtocolVersion, PowerState: powerState, Operation: operation,
		}, nil)
	}
	if request.Operation == "stage_tpm_clear" {
		if request != (powerRequest{Version: 1, Operation: "stage_tpm_clear"}) {
			return s.respond(connection, powerResponse{Error: "invalid TPM clear request"}, nil)
		}
		broker, ok := s.Broker.(interface {
			StageTPMClear(context.Context, uint32) error
		})
		if !ok {
			return s.respond(connection, powerResponse{Error: "TPM clear unavailable"}, nil)
		}
		if err := broker.StageTPMClear(requestCtx, connection.PeerCID()); err != nil {
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		return s.respond(connection, powerResponse{Version: 1, TPMClearPending: true}, nil)
	}
	if request.Operation == "set_one_time_boot_option" {
		if request.Version != bootSelectionProtocolVersion || request.OneTimeBootOption == nil || request.Action != "" || request.OperationID != "" || request.BootDevice != "" || request.MediaID != "" {
			return s.respond(connection, powerResponse{Error: "one-time boot option request is invalid"}, nil)
		}
		broker, ok := s.Broker.(oneTimeBootBroker)
		if !ok {
			return s.respond(connection, powerResponse{Error: "one-time boot options are unavailable"}, nil)
		}
		selection, err := broker.SetOneTimeBootOption(requestCtx, connection.PeerCID(), *request.OneTimeBootOption)
		if err != nil {
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		return s.respond(connection, powerResponse{Version: bootSelectionProtocolVersion, Selection: &selection}, nil)
	}
	if request.OneTimeBootOption != nil {
		return s.respond(connection, powerResponse{Error: "unexpected one-time boot option"}, nil)
	}
	if request.Operation == "set_boot_media" || request.Operation == "boot_selection" {
		if request.Version != bootSelectionProtocolVersion || request.Action != "" || request.OperationID != "" || request.BootDevice != "" ||
			(request.Operation == "boot_selection" && request.MediaID != "") {
			err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC boot selection request is invalid"}
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		broker, ok := s.Broker.(bootSelectionBroker)
		if !ok {
			err = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC media boot selection is not supported"}
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		var selection bootSelectionResponse
		if request.Operation == "set_boot_media" {
			selection, err = broker.SetBootMedia(requestCtx, connection.PeerCID(), request.MediaID)
		} else {
			selection, err = broker.BootSelection(requestCtx, connection.PeerCID())
		}
		if err != nil {
			return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
		}
		return s.respond(connection, powerResponse{Version: bootSelectionProtocolVersion, Selection: &selection}, nil)
	}
	if request.Version != 0 || request.MediaID != "" || request.OperationID != "" {
		err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power request contains unsupported boot selection fields"}
		return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
	}
	switch request.Operation {
	case "state":
		if request.Action != "" || request.BootDevice != "" {
			err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "state request must not include a value"}
		} else {
			powerState, err = s.Broker.State(requestCtx, connection.PeerCID())
		}
	case "apply":
		if request.BootDevice != "" {
			err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "power request must not include a boot device"}
		} else {
			powerState, err = s.Broker.Apply(requestCtx, connection.PeerCID(), request.Action)
		}
	case "boot_device":
		if request.Action != "" || request.BootDevice != "" {
			err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "boot device request must not include a value"}
		} else {
			bootDevice, err = s.Broker.BootDevice(requestCtx, connection.PeerCID())
		}
	case "set_boot_device":
		if request.Action != "" {
			err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "set boot device request must not include a power action"}
		} else {
			bootDevice, err = s.Broker.SetBootDevice(requestCtx, connection.PeerCID(), request.BootDevice)
		}
	default:
		err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power operation is not supported"}
	}
	if err != nil {
		return s.respond(connection, powerResponse{Error: safePowerError(err)}, err)
	}
	return s.respond(connection, powerResponse{PowerState: powerState, BootDevice: bootDevice}, nil)
}

func (s *PowerService) respond(connection clientvsock.Conn, response powerResponse, related error) error {
	if err := json.NewEncoder(connection).Encode(response); err != nil {
		writeErr := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power response cannot be sent", Cause: err}
		if related != nil {
			return diagnostic.WithRelated(writeErr, related)
		}
		return writeErr
	}
	return related
}

func safePowerError(err error) string {
	if structured := diagnostic.Primary(err); structured != nil && structured.Summary != "" {
		return structured.Summary
	}
	return "BMC power request failed"
}

type PowerExecutor interface {
	RequestRestart(context.Context, string, string, bool, string, string, vmdconfig.VMDConfig) (domain.Machine, error)
	RecoverRestart(context.Context, string, domain.PowerOperation, vmdconfig.VMDConfig) error
	FailOperation(context.Context, string, lifecycle.PowerFailure, vmdconfig.VMDConfig) error
	Inspect(context.Context, string, string, vmdconfig.VMDConfig) (domain.Machine, error)
	Apply(context.Context, string, string, string, vmdconfig.VMDConfig) error
}

type PowerBroker struct {
	Registry         StateRegistry
	Executor         PowerExecutor
	OpenStore        state.StoreOpener
	RequestReconcile func(string, vmdconfig.VMDConfig, string)
	NewID            func() (string, error)
	Now              func() time.Time
	mu               sync.Mutex
	targetLocks      map[string]chan struct{}
	workers          map[string]context.CancelCauseFunc
	workerWG         sync.WaitGroup
}

type resolvedPowerBinding struct {
	Directory string
	Binding   domain.PowerBinding
	Config    vmdconfig.VMDConfig
}

func (b *PowerBroker) State(ctx context.Context, peerCID uint32) (powerState string, returnErr error) {
	resolved, _, err := b.resolve(ctx, peerCID)
	if err != nil {
		return "", err
	}
	operationCtx, cancel := context.WithTimeout(ctx, resolved.Config.PowerRequestTimeout)
	defer cancel()
	defer func() {
		returnErr = powerOperationTimeout(ctx, operationCtx, resolved.Config.PowerRequestTimeout, returnErr)
	}()
	release, err := b.acquireTarget(operationCtx, resolved.Binding.TargetMachineID)
	if err != nil {
		return "", err
	}
	defer release()
	target, err := b.Executor.Inspect(operationCtx, resolved.Directory, resolved.Binding.TargetMachineID, resolved.Config)
	if err != nil {
		return "", err
	}
	return machinePowerState(target)
}

func (b *PowerBroker) Apply(ctx context.Context, peerCID uint32, action string) (powerState string, returnErr error) {
	powerAction := domain.PowerAction(action)
	if !powerAction.Valid() {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC power action is not supported"}
	}
	resolved, err := b.resolveBinding(ctx, peerCID)
	if err != nil {
		return "", err
	}
	target, err := b.savedPowerTarget(ctx, resolved)
	if err != nil {
		return "", err
	}
	operationCtx, cancel := context.WithTimeout(ctx, resolved.Config.PowerRequestTimeout)
	defer cancel()
	defer func() {
		returnErr = powerOperationTimeout(ctx, operationCtx, resolved.Config.PowerRequestTimeout, returnErr)
	}()
	release, err := b.acquireTarget(operationCtx, resolved.Binding.TargetMachineID)
	if err != nil {
		return "", err
	}
	defer release()
	stateValue, stateErr := machinePowerState(target)
	if stateErr != nil {
		stateValue = "unknown"
	}
	operation, created, supersededID, err := b.submitOperation(operationCtx, resolved, powerAction)
	if err != nil {
		return "", err
	}
	if created && supersededID == "" && restartPowerAction(action) && target.State == domain.MachineStopped {
		b.failAcceptedOperation(resolved, operation.ID,
			"restart_target_stopped", "restart requires a running target", "")
		return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC power restart requires a running target"}
	}
	// A superseded worker may be performing a physical transition. Its
	// durable operation identity fences completion, and an observation wait
	// is woken by the new intent without interrupting the command itself.
	if created && restartPowerAction(action) {
		if b.RequestReconcile == nil {
			b.failAcceptedOperation(resolved, operation.ID,
				"restart_reconciliation_unavailable", "restart reconciliation is unavailable", "")
			return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power restart reconciliation is unavailable"}
		}
		// Acceptance reserves the boot source durably. Physical reconciliation
		// remains asynchronous, but a caller may restore its persistent boot
		// selection as soon as it receives this acknowledgement.
		if _, err := b.requestRestart(operationCtx, resolved, powerAction != domain.PowerActionGracefulRestart, operation.InitialRuntimeGeneration, operation.ID); err != nil {
			code, summary, recommended := powerFailure(err, powerAction)
			b.failAcceptedOperation(resolved, operation.ID, code, summary, recommended)
			return "", err
		}
	}
	if created && (powerAction == domain.PowerActionOn || powerAction == domain.PowerActionForceOn) && target.State == domain.MachineStopped {
		starter, ok := b.Executor.(interface {
			RequestStart(context.Context, string, string, string, vmdconfig.VMDConfig) (domain.Machine, error)
		})
		if !ok || b.RequestReconcile == nil {
			b.failAcceptedOperation(resolved, operation.ID, "boot_acceptance_unavailable", "durable boot acceptance is unavailable", "")
			return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "durable boot acceptance is unavailable"}
		}
		if _, err := starter.RequestStart(operationCtx, resolved.Directory, target.ID, operation.ID, resolved.Config); err != nil {
			code, summary, recommended := powerFailure(err, powerAction)
			b.failAcceptedOperation(resolved, operation.ID, code, summary, recommended)
			return "", err
		}
	}
	scheduled := created && b.RequestReconcile != nil && (restartPowerAction(action) || powerAction == domain.PowerActionForceOff)
	if scheduled {
		b.RequestReconcile(resolved.Directory, restartReconciliationConfig(resolved.Config, operation.Action), target.ID)
	}
	b.startWorker(resolved, operation, scheduled)
	return stateValue, nil
}

func (b *PowerBroker) requestRestart(ctx context.Context, resolved resolvedPowerBinding, force bool, generation, operationID string) (domain.Machine, error) {
	return b.Executor.RequestRestart(ctx, resolved.Directory, resolved.Binding.TargetMachineID, force, generation, operationID, resolved.Config)
}

func (b *PowerBroker) Query(ctx context.Context, peerCID uint32, operationID string) (powerState string, operation *domain.PowerOperation, returnErr error) {
	resolved, err := b.resolveBinding(ctx, peerCID)
	if err != nil {
		return "", nil, err
	}
	store, releaseStore, err := openPowerStore(b.OpenStore, resolved.Directory, resolved.Config)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if closeErr := releaseStore(); closeErr != nil {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	target, targetErr := store.Resolve(ctx, resolved.Binding.TargetMachineID)
	if stateValue, stateErr := machinePowerState(target); targetErr == nil && stateErr == nil {
		powerState = stateValue
	} else {
		powerState = "unknown"
	}
	var found domain.PowerOperation
	if operationID == "" {
		found, err = store.LatestPowerOperation(ctx, resolved.Binding.TargetMachineID)
	} else {
		found, err = store.PowerOperation(ctx, operationID)
	}
	if errors.Is(err, identifier.ErrNotFound) && operationID == "" {
		return powerState, nil, nil
	}
	if err != nil {
		if errors.Is(err, identifier.ErrNotFound) {
			return "", nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "BMC peer is not authorized to query this power operation"}
		}
		return "", nil, err
	}
	if found.SourceBMCMachineID != resolved.Binding.BMCMachineID ||
		found.TargetMachineID != resolved.Binding.TargetMachineID {
		return "", nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "BMC peer is not authorized to query this power operation"}
	}
	operation = &found
	return powerState, operation, nil
}

func (b *PowerBroker) submitOperation(ctx context.Context, resolved resolvedPowerBinding, action domain.PowerAction) (domain.PowerOperation, bool, string, error) {
	store, releaseStore, err := openPowerStore(b.OpenStore, resolved.Directory, resolved.Config)
	if err != nil {
		return domain.PowerOperation{}, false, "", err
	}
	defer func() {
		if closeErr := releaseStore(); closeErr != nil {
			log.Printf("vm daemon: close BMC operation store after submission: %v", closeErr)
		}
	}()
	active, err := store.ActivePowerOperation(ctx, resolved.Binding.TargetMachineID)
	if err == nil {
		if coalescesPowerOperation(active.Action, action) {
			return active, false, "", nil
		}
		if !supersedesPowerOperation(active.Action, action) {
			return domain.PowerOperation{}, false, "", &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "BMC power request conflicts with a stronger active operation",
				Fields: []diagnostic.Field{{Label: "active action", Value: string(active.Action)}},
				Hint:   "query the active operation and retry after it reaches a terminal state",
			}
		}
	} else if !errors.Is(err, identifier.ErrNotFound) {
		return domain.PowerOperation{}, false, "", err
	}
	newID := b.NewID
	if newID == nil {
		newID = identifier.New
	}
	id, err := newID()
	if err != nil {
		return domain.PowerOperation{}, false, "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "BMC power operation identity cannot be generated", Cause: err}
	}
	now := b.now()
	operation := domain.PowerOperation{
		ID: id, SourceBMCMachineID: resolved.Binding.BMCMachineID,
		TargetMachineID: resolved.Binding.TargetMachineID, Action: action,
		Status: domain.PowerOperationAccepted, Phase: "accepted", CreatedAt: now, UpdatedAt: now,
	}
	if restartPowerAction(string(action)) {
		target, err := store.Resolve(ctx, resolved.Binding.TargetMachineID)
		if err != nil {
			return domain.PowerOperation{}, false, "", err
		}
		if active.Status.Active() && restartPowerAction(string(active.Action)) {
			operation.InitialRuntimeGeneration = active.InitialRuntimeGeneration
		} else if target.Runtime != nil {
			operation.InitialRuntimeGeneration = target.Runtime.Generation
		}
	}
	if action == domain.PowerActionForceRestart {
		failed, failedErr := store.LatestFailedGracefulRestart(ctx, resolved.Binding.TargetMachineID)
		if failedErr == nil {
			operation.RetryOfOperationID = failed.ID
		} else if !errors.Is(failedErr, identifier.ErrNotFound) {
			return domain.PowerOperation{}, false, "", failedErr
		}
	}
	if active.Status.Active() {
		if err := store.ReplacePowerOperation(ctx, active.ID, operation); err != nil {
			return domain.PowerOperation{}, false, "", err
		}
		return operation, true, active.ID, nil
	}
	if err := store.AddPowerOperation(ctx, operation); err != nil {
		return domain.PowerOperation{}, false, "", err
	}
	return operation, true, "", nil
}

func (b *PowerBroker) startWorker(resolved resolvedPowerBinding, operation domain.PowerOperation, scheduled bool) {
	b.mu.Lock()
	if b.workers == nil {
		b.workers = make(map[string]context.CancelCauseFunc)
	}
	if _, running := b.workers[operation.ID]; running {
		b.mu.Unlock()
		return
	}
	workerCtx, cancel := context.WithCancelCause(context.Background())
	b.workers[operation.ID] = cancel
	b.workerWG.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.workerWG.Done()
		b.runWorker(workerCtx, resolved, operation, scheduled)
	}()
}

func (b *PowerBroker) StopWorkers() {
	b.mu.Lock()
	cancels := make([]context.CancelCauseFunc, 0, len(b.workers))
	for _, cancel := range b.workers {
		cancels = append(cancels, cancel)
	}
	b.mu.Unlock()
	for _, cancel := range cancels {
		cancel(context.Canceled)
	}
	b.workerWG.Wait()
}

func (b *PowerBroker) finishWorker(operationID string) {
	b.mu.Lock()
	delete(b.workers, operationID)
	b.mu.Unlock()
}

func (b *PowerBroker) runWorker(parent context.Context, resolved resolvedPowerBinding, operation domain.PowerOperation, scheduled bool) {
	defer b.finishWorker(operation.ID)
	var err error
	if !b.now().Before(operation.CreatedAt.Add(resolved.Config.ActionTimeout)) {
		if err := b.failExpiredOperation(parent, resolved, operation); err != nil {
			log.Printf("vm daemon: warning: finalize expired BMC operation; recovery will retry: %v", err)
		}
		return
	}
	ctx, cancel := context.WithDeadline(parent, operation.CreatedAt.Add(resolved.Config.ActionTimeout))
	defer cancel()
	var started bool
	if err := b.updateOperation(ctx, resolved, func(store *state.Store) error {
		var startErr error
		started, startErr = store.StartPowerOperation(ctx, operation.ID, "executing", formatPowerOperationTime(b.now()))
		if startErr == nil && started {
			operation, startErr = store.PowerOperation(ctx, operation.ID)
		}
		return startErr
	}); err != nil {
		if ctx.Err() != nil && parent.Err() == nil {
			if err := b.failExpiredOperation(parent, resolved, operation); err != nil {
				log.Printf("vm daemon: warning: finalize expired BMC operation; recovery will retry: %v", err)
			}
			return
		}
		log.Printf("vm daemon: mark BMC power operation running: %v", err)
		return
	}
	if !started {
		return
	}
	if restartPowerAction(string(operation.Action)) || operation.Action == domain.PowerActionOn || operation.Action == domain.PowerActionForceOn {
		if b.RequestReconcile == nil {
			err = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power restart reconciliation is unavailable"}
		} else {
			if !scheduled {
				err = b.resumeOperationRestart(ctx, resolved, operation)
				if err == nil {
					b.RequestReconcile(resolved.Directory, restartReconciliationConfig(resolved.Config, operation.Action), resolved.Binding.TargetMachineID)
				}
			}
			if err == nil {
				err = b.waitForRestart(ctx, resolved, operation)
			}
		}
	} else if executor, ok := b.Executor.(interface {
		ApplyShutdownOperation(context.Context, string, domain.PowerOperation, vmdconfig.VMDConfig) error
	}); ok && (operation.Action == domain.PowerActionForceOff || operation.Action == domain.PowerActionGracefulShutdown) {
		err = executor.ApplyShutdownOperation(ctx, resolved.Directory, operation, resolved.Config)
	} else {
		err = b.executePowerAction(ctx, resolved, operation.Action)
	}
	if context.Cause(parent) != nil {
		return
	}
	if errors.Is(err, invocation.ErrOperationPreempted) {
		return
	}
	if err == nil {
		finalizeCtx := context.WithoutCancel(ctx)
		if completeErr := b.updateOperation(finalizeCtx, resolved, func(store *state.Store) error {
			return store.CompletePowerOperation(finalizeCtx, operation.ID, formatPowerOperationTime(b.now()))
		}); completeErr != nil {
			log.Printf("vm daemon: complete BMC power operation: %v", completeErr)
		}
		return
	}
	b.logPowerFailure(ctx, resolved, operation, err)
	code, summary, recommended := powerFailure(err, operation.Action)
	finalizeCtx, stopFinalization := context.WithTimeout(context.WithoutCancel(ctx), resolved.Config.FinalizationTimeout)
	defer stopFinalization()
	if failErr := b.failOperation(finalizeCtx, resolved, operation, code, summary, recommended); failErr != nil {
		log.Printf("vm daemon: fail BMC power operation: %v", failErr)
	}
}

// logPowerFailure is the asynchronous operation boundary: persist the stable
// API failure separately, but retain the full cause in daemon diagnostics.
func (b *PowerBroker) logPowerFailure(ctx context.Context, resolved resolvedPowerBinding, operation domain.PowerOperation, cause error) {
	arguments := []any{"operation_id", operation.ID, "action", operation.Action,
		"target_machine_id", operation.TargetMachineID, "source_bmc_machine_id", operation.SourceBMCMachineID,
		"state_directory", resolved.Directory}
	inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resolved.Config.FinalizationTimeout)
	defer cancel()
	machine, err := b.savedPowerTarget(inspectCtx, resolved)
	if err != nil {
		cause = errors.Join(cause, fmt.Errorf("inspect failed power operation target: %w", err))
	} else {
		arguments = append(arguments, "machine", machine.Name, "machine_state", machine.State)
		if machine.Runtime != nil {
			arguments = append(arguments, "runtime_generation", machine.Runtime.Generation, "runtime_phase", machine.Runtime.Phase)
		}
		if machine.BootIntent != nil {
			arguments = append(arguments, "boot_intent_id", machine.BootIntent.ID, "boot_source", machine.BootIntent.Option.Source, "boot_obstruction", machine.BootIntent.Obstruction)
		}
	}
	arguments = append(arguments, "error", cause)
	logging.Error(ctx, "BMC power operation failed", arguments...)
}

func (b *PowerBroker) failExpiredOperation(ctx context.Context, resolved resolvedPowerBinding, operation domain.PowerOperation) error {
	b.logPowerFailure(ctx, resolved, operation, fmt.Errorf("power operation exceeded its action deadline: %w", context.DeadlineExceeded))
	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resolved.Config.FinalizationTimeout)
	defer cancel()
	return b.failOperation(finalizeCtx, resolved, operation, "action_deadline_exceeded", "power operation exceeded its action deadline", "")
}

func (b *PowerBroker) failOperation(ctx context.Context, resolved resolvedPowerBinding, operation domain.PowerOperation, code, summary string, recommended domain.PowerAction) error {
	release, err := b.acquireTarget(ctx, resolved.Binding.TargetMachineID)
	if err != nil {
		return err
	}
	defer release()
	return b.Executor.FailOperation(ctx, resolved.Directory, lifecycle.PowerFailure{Operation: operation, Code: code, Summary: summary, Recommended: recommended, At: b.now()}, resolved.Config)
}

func (b *PowerBroker) resumeOperationRestart(ctx context.Context, resolved resolvedPowerBinding, operation domain.PowerOperation) error {
	return b.Executor.RecoverRestart(ctx, resolved.Directory, operation, resolved.Config)
}

func (b *PowerBroker) updateOperation(ctx context.Context, resolved resolvedPowerBinding, update func(*state.Store) error) (returnErr error) {
	store, releaseStore, err := openPowerStore(b.OpenStore, resolved.Directory, resolved.Config)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := releaseStore(); closeErr != nil {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	return update(store)
}

func (b *PowerBroker) executePowerAction(ctx context.Context, resolved resolvedPowerBinding, action domain.PowerAction) error {
	if action == domain.PowerActionForceOff {
		current, err := b.savedPowerTarget(ctx, resolved)
		if err != nil {
			return err
		}
		if current.State == domain.MachineStopped && current.Runtime == nil && current.BootIntent == nil {
			return nil
		}
		return b.Executor.Apply(ctx, resolved.Directory, resolved.Binding.TargetMachineID, string(action), resolved.Config)
	}
	current, err := b.Executor.Inspect(ctx, resolved.Directory, resolved.Binding.TargetMachineID, resolved.Config)
	if err != nil {
		return err
	}
	stateValue, err := machinePowerState(current)
	if err == nil && ((action == domain.PowerActionOn || action == domain.PowerActionForceOn) && stateValue == "on" ||
		(action == domain.PowerActionForceOff || action == domain.PowerActionGracefulShutdown) && stateValue == "off") {
		return nil
	}
	return b.Executor.Apply(ctx, resolved.Directory, resolved.Binding.TargetMachineID, string(action), resolved.Config)
}

func (b *PowerBroker) waitForRestart(ctx context.Context, resolved resolvedPowerBinding, operation domain.PowerOperation) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	lastRequest := b.now()
	for {
		var machine domain.Machine
		err := b.updateOperation(ctx, resolved, func(store *state.Store) error {
			op, err := store.PowerOperation(ctx, operation.ID)
			if err != nil {
				return err
			}
			if !op.Status.Active() {
				return invocation.ErrOperationPreempted
			}
			machine, err = store.MachineByID(ctx, resolved.Binding.TargetMachineID)
			return err
		})
		if err != nil {
			return err
		}
		if machine.BootIntent != nil && machine.BootIntent.PowerOperationID != operation.ID {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart intent was replaced by another operation"}
		}
		if machine.BootIntent != nil && machine.State == domain.MachineStopped && machine.Runtime == nil && b.RequestReconcile != nil && b.now().Sub(lastRequest) >= time.Second {
			// A preparation failure has no running process for exit monitoring
			// to observe. Retry this exact target while its operation is active.
			b.RequestReconcile(resolved.Directory, restartReconciliationConfig(resolved.Config, operation.Action), operation.TargetMachineID)
			lastRequest = b.now()
		}
		if machine.BootIntent == nil && machine.State == domain.MachineRunning && machine.Runtime != nil {
			if operation.Action != domain.PowerActionOn && operation.Action != domain.PowerActionForceOn && machine.Runtime.Generation == operation.InitialRuntimeGeneration {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC restart intent was canceled before a replacement started"}
			}
			return nil
		}
		phase := ""
		budget := resolved.Config.GracefulShutdownTimeout
		if operation.Action != domain.PowerActionGracefulRestart {
			budget = resolved.Config.ForcedShutdownTimeout
		}
		if machine.State == domain.MachineStopped || (machine.Runtime != nil && machine.Runtime.Generation != operation.InitialRuntimeGeneration) {
			phase, budget = "waiting_boot", resolved.Config.RuntimeLaunchTimeout
		} else if machine.Runtime != nil && machine.Runtime.Phase == domain.RuntimeCleaning {
			phase = "waiting_shutdown"
		}
		if phase != "" {
			if operation.Phase != phase {
				if err := b.updateOperation(ctx, resolved, func(store *state.Store) error {
					var err error
					operation, err = store.SetPowerOperationPhase(ctx, operation.ID, phase, formatPowerOperationTime(b.now()))
					return err
				}); err != nil {
					return err
				}
			}
			if !operation.Status.Active() {
				return invocation.ErrOperationPreempted
			}
			if !b.now().Before(operation.UpdatedAt.Add(budget)) {
				cause := error(context.DeadlineExceeded)
				if phase == "waiting_boot" {
					cause = errors.Join(errPowerRestartBootTimeout, cause)
				}
				return &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "BMC restart phase timed out",
					Fields: []diagnostic.Field{{Label: "restart phase", Value: phase}, {Label: "configured timeout", Value: budget.String()}}, Cause: cause}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func restartReconciliationConfig(config vmdconfig.VMDConfig, action domain.PowerAction) vmdconfig.VMDConfig {
	shutdown := config.ForcedShutdownTimeout
	if action == domain.PowerActionGracefulRestart {
		shutdown = config.GracefulShutdownTimeout
	}
	budget := shutdown + config.RuntimeLaunchTimeout + config.CleanupTimeout
	if budget > config.ActionTimeout {
		budget = config.ActionTimeout
	}
	if budget > config.ReconciliationTimeout {
		config.ReconciliationTimeout = budget
	}
	return config
}

func (b *PowerBroker) savedPowerTarget(ctx context.Context, resolved resolvedPowerBinding) (machine domain.Machine, returnErr error) {
	store, releaseStore, err := openPowerStore(b.OpenStore, resolved.Directory, resolved.Config)
	if err != nil {
		return domain.Machine{}, err
	}
	defer func() {
		if closeErr := releaseStore(); closeErr != nil {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	return store.Resolve(ctx, resolved.Binding.TargetMachineID)
}

func (b *PowerBroker) failAcceptedOperation(resolved resolvedPowerBinding, id, code, summary string, recommended domain.PowerAction) {
	store, releaseStore, err := openPowerStore(b.OpenStore, resolved.Directory, resolved.Config)
	if err != nil {
		log.Printf("vm daemon: open BMC operation store after rejected execution: %v", err)
		return
	}
	defer func() {
		if closeErr := releaseStore(); closeErr != nil {
			log.Printf("vm daemon: close BMC operation store after rejected execution: %v", closeErr)
		}
	}()
	if err := store.FailPowerOperation(context.Background(), id, code, summary, recommended, formatPowerOperationTime(b.now())); err != nil {
		log.Printf("vm daemon: persist rejected BMC operation: %v", err)
	}
}

func (b *PowerBroker) now() time.Time {
	if b.Now != nil {
		return b.Now().UTC()
	}
	return time.Now().UTC()
}

func formatPowerOperationTime(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }

func powerFailure(err error, action domain.PowerAction) (string, string, domain.PowerAction) {
	if errors.Is(err, errPowerRestartBootTimeout) {
		return "restart_boot_timeout", "target did not boot before the deadline", domain.PowerActionForceRestart
	}
	if (action == domain.PowerActionGracefulRestart || action == domain.PowerActionGracefulShutdown) &&
		(diagnostic.IsCode(err, diagnostic.CodeTimeout) || errors.Is(err, context.DeadlineExceeded)) {
		return "graceful_shutdown_timeout", "target did not complete graceful shutdown before the deadline", domain.PowerActionForceRestart
	}
	code := "power_operation_failed"
	if structured := diagnostic.Primary(err); structured != nil && structured.Code != "" {
		code = string(structured.Code)
	}
	return code, "target power operation did not complete", ""
}

var errPowerRestartBootTimeout = errors.New("BMC restart boot deadline exceeded")

func coalescesPowerOperation(active, incoming domain.PowerAction) bool {
	if active == incoming {
		return true
	}
	return incoming == domain.PowerActionGracefulRestart &&
		(active == domain.PowerActionForceRestart || active == domain.PowerActionPowerCycle || active == domain.PowerActionACPowerCycle)
}

func supersedesPowerOperation(active, incoming domain.PowerAction) bool {
	if incoming == domain.PowerActionForceRestart || incoming == domain.PowerActionPowerCycle ||
		incoming == domain.PowerActionACPowerCycle || incoming == domain.PowerActionForceOff {
		return active != incoming
	}
	return false
}

func (b *PowerBroker) BootDevice(ctx context.Context, peerCID uint32) (string, error) {
	selection, err := b.BootSelection(ctx, peerCID)
	return selection.Pending.Device, err
}

func (b *PowerBroker) SetBootDevice(ctx context.Context, peerCID uint32, device string) (string, error) {
	if device == "network" {
		_, err := b.SetOneTimeBootOption(ctx, peerCID, oneTimeBootOption{Source: domain.BootNetwork})
		return device, err
	}
	if device != "disk" {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC boot device is not supported"}
	}
	_, err := b.withBootSelection(ctx, peerCID, func(ctx context.Context, store *state.Store, binding domain.PowerBinding, target domain.Machine) (bootSelectionResponse, error) {
		saved, err := store.Update(ctx, target.ID, func(current *domain.Machine) error { current.BootSetting = nil; return nil })
		return machineBootSelection(saved), err
	})
	return device, err
}

func withBoundTarget[T any](ctx context.Context, open state.StoreOpener, resolved resolvedPowerBinding, operation func(*state.Store, domain.Machine) (T, error)) (_ T, returnErr error) {
	var zero T
	store, releaseStore, err := openPowerStore(open, resolved.Directory, resolved.Config)
	if err != nil {
		return zero, err
	}
	defer func() {
		if closeErr := releaseStore(); closeErr != nil {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	release, err := store.ClaimMachineOperation(ctx, resolved.Binding.TargetMachineID)
	if err != nil {
		return zero, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			returnErr = retainCleanup(returnErr, releaseErr)
		}
	}()
	target, err := store.Resolve(ctx, resolved.Binding.TargetMachineID)
	if err != nil {
		return zero, err
	}
	return operation(store, target)
}

func (b *PowerBroker) resolve(ctx context.Context, peerCID uint32) (resolvedPowerBinding, domain.Machine, error) {
	resolved, err := b.resolveBinding(ctx, peerCID)
	if err != nil {
		return resolvedPowerBinding{}, domain.Machine{}, err
	}
	target, err := b.Executor.Inspect(ctx, resolved.Directory, resolved.Binding.TargetMachineID, resolved.Config)
	if err != nil {
		return resolvedPowerBinding{}, domain.Machine{}, err
	}
	return resolved, target, nil
}

func (b *PowerBroker) resolveBinding(ctx context.Context, peerCID uint32) (resolvedPowerBinding, error) {
	if b.Registry == nil || b.Executor == nil {
		return resolvedPowerBinding{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power broker is unavailable"}
	}
	directories, err := b.Registry.Directories()
	if err != nil {
		return resolvedPowerBinding{}, err
	}
	var candidates []resolvedPowerBinding
	var related []error
	for _, directory := range directories {
		config := vmdconfig.Default()
		if registry, ok := b.Registry.(StateConfigurationRegistry); ok {
			config, err = registry.Configuration(directory)
			if err != nil {
				related = append(related, err)
				continue
			}
		}
		if _, err := os.Stat(filepath.Join(directory, "state.db")); err != nil {
			related = append(related, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "registered state database cannot be inspected", Fields: []diagnostic.Field{{Label: "expected path", Value: filepath.Join(directory, "state.db")}}, Cause: err})
			continue
		}
		store, releaseStore, err := openPowerStore(b.OpenStore, directory, config)
		if err != nil {
			related = append(related, err)
			continue
		}
		binding, bindingErr := store.PowerBindingForCID(ctx, peerCID)
		var bmc domain.Machine
		if bindingErr == nil {
			bmc, bindingErr = store.Resolve(ctx, binding.BMCMachineID)
		}
		closeErr := releaseStore()
		if bindingErr == nil {
			if bmc.VsockCID == peerCID && (bmc.State == domain.MachineRunning || bmc.State == domain.MachineFrozen) {
				candidates = append(candidates, resolvedPowerBinding{Directory: directory, Binding: binding, Config: config})
			}
		} else if !errors.Is(bindingErr, identifier.ErrNotFound) {
			related = append(related, bindingErr)
		}
		if closeErr != nil {
			related = append(related, closeErr)
		}
	}
	if len(candidates) == 0 {
		failure := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "BMC peer is not authorized to control a machine", Fields: []diagnostic.Field{{Label: "peer CID", Value: fmt.Sprint(peerCID)}}, Hint: "declare power_target for this BMC in the stack and run 'vm stack up'"}
		if len(related) != 0 {
			failure.Related = related
		}
		return resolvedPowerBinding{}, failure
	}
	if len(candidates) != 1 {
		return resolvedPowerBinding{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "BMC peer identity is ambiguous across registered state directories", Fields: []diagnostic.Field{{Label: "peer CID", Value: fmt.Sprint(peerCID)}}, Hint: "use unique BMC vsock CIDs or remove stale daemon state-directory registrations"}
	}
	return candidates[0], nil
}

func openPowerStore(open state.StoreOpener, directory string, config vmdconfig.VMDConfig) (*state.Store, func() error, error) {
	if open != nil {
		return open(directory, config)
	}
	store, err := state.New(directory, config)
	if err != nil {
		return nil, nil, err
	}
	return store, store.Close, nil
}

func (b *PowerBroker) targetLock(target string) chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.targetLocks == nil {
		b.targetLocks = make(map[string]chan struct{})
	}
	lock := b.targetLocks[target]
	if lock == nil {
		lock = make(chan struct{}, 1)
		lock <- struct{}{}
		b.targetLocks[target] = lock
	}
	return lock
}

func (b *PowerBroker) acquireTarget(ctx context.Context, target string) (func(), error) {
	lock := b.targetLock(target)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-lock:
		return func() { lock <- struct{}{} }, nil
	}
}

func powerOperationTimeout(parent, operation context.Context, timeout time.Duration, err error) error {
	if err == nil || parent.Err() != nil || !errors.Is(context.Cause(operation), context.DeadlineExceeded) {
		return err
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeTimeout, Summary: "BMC power operation timed out",
		Fields: []diagnostic.Field{{Label: "configured timeout", Value: timeout.String()}},
		Cause:  err,
	}
}

func machinePowerState(machine domain.Machine) (string, error) {
	if machine.BootIntent != nil && machine.State == domain.MachineStopped {
		fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "boot intent", Value: machine.BootIntent.ID}, {Label: "boot source", Value: machine.BootIntent.Option.Source}}
		summary := "accepted boot is pending recovery"
		code := diagnostic.CodeUnavailable
		if machine.BootIntent.Obstruction != "" {
			summary = "accepted boot is obstructed"
			code = diagnostic.CodeConflict
			fields = append(fields, diagnostic.Field{Label: "reason", Value: machine.BootIntent.Obstruction})
		}
		if machine.Runtime != nil {
			fields = append(fields, diagnostic.Field{Label: "runtime generation", Value: machine.Runtime.Generation})
		}
		return "", &diagnostic.Error{Code: code, Summary: summary, Fields: fields}
	}
	switch machine.State {
	case domain.MachineRunning, domain.MachineFrozen:
		return "on", nil
	case domain.MachineStopped:
		if machine.Runtime != nil {
			return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "target machine has an unfinished runtime without accepted boot intent", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "runtime generation", Value: machine.Runtime.Generation}, {Label: "runtime phase", Value: string(machine.Runtime.Phase)}}}
		}
		return "off", nil
	default:
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "target machine has an unsupported power state"}
	}
}

func restartPowerAction(action string) bool {
	switch action {
	case "PowerCycle", "ACPowerCycle", "ForceRestart", "GracefulRestart":
		return true
	default:
		return false
	}
}

func (b *PowerBroker) StageTPMClear(ctx context.Context, cid uint32) error {
	resolved, err := b.resolveBinding(ctx, cid)
	if err != nil {
		return err
	}
	release, err := b.acquireTarget(ctx, resolved.Binding.TargetMachineID)
	if err != nil {
		return err
	}
	defer release()
	_, err = withBoundTarget(ctx, b.OpenStore, resolved, func(_ *state.Store, target domain.Machine) (struct{}, error) {
		return struct{}{}, lifecycle.StageBoundTPMClear(resolved.Directory, target)
	})
	return err
}
