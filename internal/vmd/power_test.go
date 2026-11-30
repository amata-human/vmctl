// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	clientvsock "github.com/NVIDIA/vmctl/internal/clients/vsock"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type fixedStateRegistry struct {
	directories   []string
	configuration vmdconfig.VMDConfig
}

func (r fixedStateRegistry) Register(context.Context, string, vmdconfig.VMDConfig) error { return nil }
func (r fixedStateRegistry) Directories() ([]string, error) {
	return append([]string(nil), r.directories...), nil
}
func (r fixedStateRegistry) Configuration(string) (vmdconfig.VMDConfig, error) {
	if r.configuration == (vmdconfig.VMDConfig{}) {
		return vmdconfig.Default(), nil
	}
	return r.configuration, nil
}

type recordingPowerExecutor struct {
	storedPowerLifecycle
	machines      map[string]domain.Machine
	inspectErrors map[string]error
	actions       []string
	applied       chan string
}

func (e *recordingPowerExecutor) Inspect(_ context.Context, _, target string, _ vmdconfig.VMDConfig) (domain.Machine, error) {
	if err := e.inspectErrors[target]; err != nil {
		return domain.Machine{}, err
	}
	return e.machines[target], nil
}

func (e *recordingPowerExecutor) Apply(_ context.Context, _, target, action string, _ vmdconfig.VMDConfig) error {
	recorded := target + ":" + action
	e.actions = append(e.actions, recorded)
	if e.applied != nil {
		e.applied <- recorded
	}
	return nil
}

func TestPowerBrokerAuthenticatesPeerCIDAndCommitsForceRestart(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	target := domain.Machine{
		ID: "target-id", Name: "target", State: domain.MachineRunning,
		Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning, Accelerator: acceleration.TCG},
	}
	if err := store.Add(t.Context(), bmc); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	executor := &recordingPowerExecutor{machines: map[string]domain.Machine{bmc.ID: bmc, target.ID: target}}
	type reconcileRequest struct {
		directory string
		config    vmdconfig.VMDConfig
		machineID string
	}
	var requested []reconcileRequest
	reconcileRequested := make(chan struct{}, 1)
	broker := &PowerBroker{
		Registry: fixedStateRegistry{directories: []string{directory}}, Executor: executor,
		RequestReconcile: func(directory string, config vmdconfig.VMDConfig, machineID string) {
			requested = append(requested, reconcileRequest{directory: directory, config: config, machineID: machineID})
			reconcileRequested <- struct{}{}
		},
	}
	t.Cleanup(broker.StopWorkers)
	stateValue, err := broker.State(t.Context(), 88)
	if err != nil || stateValue != "on" {
		t.Fatalf("State = %q, %v", stateValue, err)
	}
	requestReconcile := broker.RequestReconcile
	broker.RequestReconcile = nil
	if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err == nil || err.Error() != "BMC power restart reconciliation is unavailable" {
		t.Fatalf("Apply without background reconciliation error = %q", err)
	}
	broker.RequestReconcile = requestReconcile
	stateValue, err = broker.Apply(t.Context(), 88, "ForceRestart")
	if err != nil || stateValue != "on" {
		t.Fatalf("Apply = %q, %v", stateValue, err)
	}
	if len(executor.actions) != 0 {
		t.Fatalf("committed restart executed synchronously: actions = %#v", executor.actions)
	}
	select {
	case <-reconcileRequested:
	case <-time.After(time.Second):
		t.Fatal("background restart reconciliation was not requested")
	}
	wantRequest := []reconcileRequest{{directory: directory, config: restartReconciliationConfig(vmdconfig.Default(), domain.PowerActionForceRestart), machineID: target.ID}}
	if !reflect.DeepEqual(requested, wantRequest) {
		t.Fatalf("reconciliation requests = %#v, want %#v", requested, wantRequest)
	}
	bootDevice, err := broker.BootDevice(t.Context(), 88)
	if err != nil || bootDevice != "disk" {
		t.Fatalf("BootDevice = %q, %v", bootDevice, err)
	}
	bootDevice, err = broker.SetBootDevice(t.Context(), 88, "network")
	if err != nil || bootDevice != "network" {
		t.Fatalf("SetBootDevice = %q, %v", bootDevice, err)
	}
	bootDevice, err = broker.BootDevice(t.Context(), 88)
	if err != nil || bootDevice != "network" {
		t.Fatalf("BootDevice after set = %q, %v", bootDevice, err)
	}
	stored := state.MustNew(directory)
	defer func() {
		if closeErr := stored.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	armed, err := stored.Resolve(t.Context(), target.ID)
	if err != nil || !testPendingNetwork(armed) || armed.BootIntent == nil || !armed.BootIntent.Force ||
		armed.BootIntent.Accelerator != acceleration.TCG || armed.Runtime == nil ||
		armed.Runtime.Generation != target.Runtime.Generation {
		t.Fatalf("stored target = %#v, %v", armed, err)
	}
	bootDevice, err = broker.SetBootDevice(t.Context(), 88, "disk")
	if err != nil || bootDevice != "disk" {
		t.Fatalf("SetBootDevice disk = %q, %v", bootDevice, err)
	}
	disarmed, err := stored.Resolve(t.Context(), target.ID)
	if err != nil || testPendingNetwork(disarmed) {
		t.Fatalf("disarmed target = %#v, %v", disarmed, err)
	}
	if _, err := broker.State(t.Context(), 89); err == nil {
		t.Fatal("unauthorized peer CID was accepted")
	}
}

func TestMachinePowerStateDoesNotReportUnresolvedRuntimeAsOff(t *testing.T) {
	machine := domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped, Runtime: &domain.Runtime{Generation: "runtime-generation", Phase: domain.RuntimeLaunching}}
	state, err := machinePowerState(machine)
	if state != "" || err == nil || !strings.Contains(err.Error(), "unfinished runtime without accepted boot intent") {
		t.Fatalf("machinePowerState() = %q, %v; want unavailable recovery state", state, err)
	}
}

func TestPowerBrokerQueryDoesNotRequirePhysicalTargetInspection(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineRunning}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	operation := domain.PowerOperation{
		ID: "operation-id", SourceBMCMachineID: bmc.ID, TargetMachineID: target.ID,
		Action: domain.PowerActionGracefulRestart, Status: domain.PowerOperationAccepted,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddPowerOperation(t.Context(), operation); err != nil {
		t.Fatal(err)
	}
	if err := store.FailPowerOperation(t.Context(), operation.ID, "graceful_shutdown_timeout", "timed out", domain.PowerActionForceRestart, formatPowerOperationTime(now)); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	broker := &PowerBroker{
		Registry: fixedStateRegistry{directories: []string{directory}},
		Executor: &recordingPowerExecutor{
			machines:      map[string]domain.Machine{bmc.ID: bmc},
			inspectErrors: map[string]error{target.ID: errors.New("target inspection unavailable")},
		},
	}
	powerState, found, err := broker.Query(t.Context(), bmc.VsockCID, operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if powerState != "on" || found == nil || found.ID != operation.ID || found.Status != domain.PowerOperationFailed {
		t.Fatalf("Query() = %q, %#v; want saved power and failed operation", powerState, found)
	}
}

func TestPowerBrokerCoalescesDuplicateRestartDuringStoppedTransition(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineStopped}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	operation := domain.PowerOperation{
		ID: "force-id", SourceBMCMachineID: bmc.ID, TargetMachineID: target.ID,
		Action: domain.PowerActionForceRestart, Status: domain.PowerOperationRunning,
		Phase: "executing", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddPowerOperation(t.Context(), operation); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	broker := &PowerBroker{
		Registry:         fixedStateRegistry{directories: []string{directory}},
		Executor:         &recordingPowerExecutor{machines: map[string]domain.Machine{bmc.ID: bmc, target.ID: target}},
		RequestReconcile: func(string, vmdconfig.VMDConfig, string) {},
		NewID: func() (string, error) {
			return "", errors.New("duplicate request created a new operation")
		},
	}
	t.Cleanup(broker.StopWorkers)
	powerState, err := broker.Apply(t.Context(), bmc.VsockCID, "ForceRestart")
	if err != nil || powerState != "off" {
		t.Fatalf("duplicate ForceRestart = %q, %v", powerState, err)
	}
	_, duplicate, err := broker.Query(t.Context(), bmc.VsockCID, "")
	if err != nil || duplicate == nil || duplicate.ID != operation.ID {
		t.Fatalf("duplicate query = %#v, %v", duplicate, err)
	}
}

func TestPowerBrokerBootDeviceDoesNotWaitForMachineOperationClaim(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineStopped}
	if err := store.Add(t.Context(), bmc); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	release, err := store.ClaimMachineOperation(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			t.Error(releaseErr)
		}
		if closeErr := store.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	config := vmdconfig.Default()
	config.PowerRequestTimeout = time.Second
	broker := &PowerBroker{
		Registry: fixedStateRegistry{directories: []string{directory}, configuration: config},
		Executor: &recordingPowerExecutor{machines: map[string]domain.Machine{bmc.ID: bmc, target.ID: target}},
	}
	if _, err := broker.SetBootDevice(t.Context(), bmc.VsockCID, "network"); err != nil {
		t.Fatalf("SetBootDevice() blocked on the runtime claim: %v", err)
	}
	saved, err := store.Resolve(t.Context(), target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !testPendingNetwork(saved) {
		t.Fatal("future network selection was not committed")
	}
}

type memoryPowerConnection struct {
	mu     sync.Mutex
	input  *bytes.Reader
	output bytes.Buffer
	cid    uint32
}

var _ clientvsock.Conn = (*memoryPowerConnection)(nil)

func (c *memoryPowerConnection) Read(payload []byte) (int, error) { return c.input.Read(payload) }
func (c *memoryPowerConnection) Write(payload []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.output.Write(payload)
}
func (*memoryPowerConnection) Close() error                { return nil }
func (*memoryPowerConnection) SetDeadline(time.Time) error { return nil }
func (c *memoryPowerConnection) PeerCID() uint32           { return c.cid }

type fixedPowerBroker struct{}

func (fixedPowerBroker) State(context.Context, uint32) (string, error) { return "off", nil }
func (fixedPowerBroker) Apply(context.Context, uint32, string) (string, error) {
	return "on", nil
}
func (fixedPowerBroker) BootDevice(context.Context, uint32) (string, error) { return "disk", nil }
func (fixedPowerBroker) SetBootDevice(_ context.Context, _ uint32, device string) (string, error) {
	return device, nil
}

type queryingPowerBroker struct {
	fixedPowerBroker
	peerCID     uint32
	operationID string
}

func (b *queryingPowerBroker) Query(_ context.Context, peerCID uint32, operationID string) (string, *domain.PowerOperation, error) {
	b.peerCID = peerCID
	b.operationID = operationID
	return "on", &domain.PowerOperation{
		ID: operationID, SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id",
		Action: domain.PowerActionGracefulRestart, Status: domain.PowerOperationRunning,
	}, nil
}

func TestPowerServiceReturnsAuthenticatedOperationQuery(t *testing.T) {
	broker := &queryingPowerBroker{}
	service := &PowerService{Broker: broker, Deadline: time.Second}
	connection := &memoryPowerConnection{
		input: bytes.NewReader([]byte(`{"version":2,"operation":"query","operation_id":"operation-id"}`)), cid: 88,
	}
	if err := service.handle(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	if broker.peerCID != 88 || broker.operationID != "operation-id" {
		t.Fatalf("query = cid %d operation %q", broker.peerCID, broker.operationID)
	}
	var response powerResponse
	if err := json.Unmarshal(connection.output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Version != powerOperationProtocolVersion || response.PowerState != "on" ||
		response.Operation == nil || response.Operation.ID != "operation-id" ||
		response.Operation.Status != domain.PowerOperationRunning {
		t.Fatalf("response = %#v", response)
	}
}

func TestPowerBrokerSupersedesGracefulWithForceAndCoalescesWeakerRestart(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineRunning,
		Runtime: &domain.Runtime{Generation: "generation", Phase: domain.RuntimeRunning, Accelerator: acceleration.TCG}}
	for _, machine := range []domain.Machine{bmc, target} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	ids := []string{"graceful-id", "force-id"}
	broker := &PowerBroker{
		Registry:         fixedStateRegistry{directories: []string{directory}},
		Executor:         &recordingPowerExecutor{machines: map[string]domain.Machine{bmc.ID: bmc, target.ID: target}},
		RequestReconcile: func(string, vmdconfig.VMDConfig, string) {},
		NewID: func() (string, error) {
			id := ids[0]
			ids = ids[1:]
			return id, nil
		},
	}
	t.Cleanup(broker.StopWorkers)
	if _, err := broker.Apply(t.Context(), bmc.VsockCID, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	gracefulState, graceful, err := broker.Query(t.Context(), bmc.VsockCID, "")
	if err != nil || gracefulState != "on" || graceful == nil || graceful.ID != "graceful-id" {
		t.Fatalf("graceful query = %q, %#v, %v", gracefulState, graceful, err)
	}
	if _, err := broker.Apply(t.Context(), bmc.VsockCID, "ForceRestart"); err != nil {
		t.Fatal(err)
	}
	_, force, err := broker.Query(t.Context(), bmc.VsockCID, "")
	if err != nil || force == nil || force.ID != "force-id" || force.Action != domain.PowerActionForceRestart {
		t.Fatalf("force query = %#v, %v", force, err)
	}
	_, superseded, err := broker.Query(t.Context(), bmc.VsockCID, "graceful-id")
	if err != nil || superseded == nil || superseded.Status != domain.PowerOperationSuperseded ||
		superseded.SupersededByOperationID != "force-id" {
		t.Fatalf("superseded query = %#v, %v", superseded, err)
	}
	if _, err := broker.Apply(t.Context(), bmc.VsockCID, "GracefulRestart"); err != nil {
		t.Fatal(err)
	}
	_, coalesced, err := broker.Query(t.Context(), bmc.VsockCID, "")
	if err != nil || coalesced == nil || coalesced.ID != "force-id" {
		t.Fatalf("coalesced query = %#v, %v", coalesced, err)
	}
}

type failingPowerBroker struct{ err error }

func (b failingPowerBroker) State(context.Context, uint32) (string, error) { return "", b.err }
func (b failingPowerBroker) Apply(context.Context, uint32, string) (string, error) {
	return "", b.err
}
func (b failingPowerBroker) BootDevice(context.Context, uint32) (string, error) { return "", b.err }
func (b failingPowerBroker) SetBootDevice(context.Context, uint32, string) (string, error) {
	return "", b.err
}

type signalingPowerBroker struct{ called chan struct{} }

func (b signalingPowerBroker) State(context.Context, uint32) (string, error) {
	close(b.called)
	return "off", nil
}
func (b signalingPowerBroker) Apply(context.Context, uint32, string) (string, error) {
	return "", errors.New("unexpected Apply call")
}
func (b signalingPowerBroker) BootDevice(context.Context, uint32) (string, error) {
	return "", errors.New("unexpected BootDevice call")
}
func (b signalingPowerBroker) SetBootDevice(context.Context, uint32, string) (string, error) {
	return "", errors.New("unexpected SetBootDevice call")
}

func TestPowerServiceRoutesAuthenticatedBootDeviceRequest(t *testing.T) {
	request, err := json.Marshal(powerRequest{Operation: "set_boot_device", BootDevice: "network"})
	if err != nil {
		t.Fatal(err)
	}
	connection := &memoryPowerConnection{input: bytes.NewReader(request), cid: 71}
	service := &PowerService{Broker: fixedPowerBroker{}, Deadline: time.Second}
	if err := service.handle(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	var response powerResponse
	if err := json.Unmarshal(connection.output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.BootDevice != "network" || response.Error != "" {
		t.Fatalf("response = %#v", response)
	}
}

func TestPowerServiceWaitsForStateRemovalLock(t *testing.T) {
	request, err := json.Marshal(powerRequest{Operation: "state"})
	if err != nil {
		t.Fatal(err)
	}
	connection := &memoryPowerConnection{input: bytes.NewReader(request), cid: 71}
	called := make(chan struct{})
	var stateMu stateAccess
	if err := stateMu.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	locked := true
	defer func() {
		if locked {
			stateMu.Unlock()
		}
	}()
	service := &PowerService{Broker: signalingPowerBroker{called: called}, Deadline: time.Second, stateMu: &stateMu}
	done := make(chan error, 1)
	go func() { done <- service.handle(t.Context(), connection) }()
	select {
	case <-called:
		t.Fatal("BMC state access started while state removal lock was held")
	case <-time.After(50 * time.Millisecond):
	}
	stateMu.Unlock()
	locked = false
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("BMC state access did not resume after state removal lock was released")
	}
}

func TestPowerServiceMatchesBMCMockJSONContract(t *testing.T) {
	request, err := json.Marshal(powerRequest{Operation: "apply", Action: "On"})
	if err != nil {
		t.Fatal(err)
	}
	connection := &memoryPowerConnection{input: bytes.NewReader(request), cid: 71}
	service := &PowerService{Broker: fixedPowerBroker{}, Deadline: time.Second}
	if err := service.handle(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	var response powerResponse
	if err := json.Unmarshal(connection.output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.PowerState != "on" || response.Error != "" {
		t.Fatalf("response = %#v", response)
	}
}

func TestPowerServiceReturnsBrokerFailureForDaemonLoggingAfterSafeResponse(t *testing.T) {
	cause := &diagnostic.Error{
		Code: diagnostic.CodeTimeout, Summary: "BMC power operation timed out",
		Fields: []diagnostic.Field{{Label: "configured timeout", Value: "20ms"}},
		Cause:  context.DeadlineExceeded,
	}
	request, err := json.Marshal(powerRequest{Operation: "state"})
	if err != nil {
		t.Fatal(err)
	}
	connection := &memoryPowerConnection{input: bytes.NewReader(request), cid: 71}
	service := &PowerService{Broker: failingPowerBroker{err: cause}, Deadline: time.Second}
	err = service.handle(t.Context(), connection)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("handle() error = %v, want broker failure retained for daemon logging", err)
	}
	var response powerResponse
	if decodeErr := json.Unmarshal(connection.output.Bytes(), &response); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if response.Error != cause.Summary {
		t.Fatalf("guest response error = %q, want safe summary %q", response.Error, cause.Summary)
	}
}

type timeoutPowerExecutor struct {
	storedPowerLifecycle
	bmc         domain.Machine
	target      domain.Machine
	targetCalls int
}

func (e *timeoutPowerExecutor) Inspect(ctx context.Context, _, target string, _ vmdconfig.VMDConfig) (domain.Machine, error) {
	if target == e.bmc.ID {
		return e.bmc, nil
	}
	e.targetCalls++
	if e.targetCalls == 1 {
		return e.target, nil
	}
	<-ctx.Done()
	return domain.Machine{}, ctx.Err()
}

func (*timeoutPowerExecutor) Apply(context.Context, string, string, string, vmdconfig.VMDConfig) error {
	return nil
}

func TestPowerBrokerUsesRegisteredPowerRequestTimeout(t *testing.T) {
	directory := t.TempDir()
	store := state.MustNew(directory)
	bmc := domain.Machine{ID: "bmc-id", Name: "bmc", VsockCID: 91, State: domain.MachineRunning}
	target := domain.Machine{ID: "target-id", Name: "target", State: domain.MachineRunning}
	if err := store.Add(t.Context(), bmc); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	config := vmdconfig.Default()
	config.PowerRequestTimeout = 20 * time.Millisecond
	broker := &PowerBroker{
		Registry: fixedStateRegistry{directories: []string{directory}, configuration: config},
		Executor: &timeoutPowerExecutor{bmc: bmc, target: target},
	}
	_, err := broker.State(t.Context(), bmc.VsockCID)
	if err == nil {
		t.Fatal("State() error = nil, want timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("State() error = %v, want deadline cause", err)
	}
	structured := diagnostic.Primary(err)
	if structured == nil || structured.Code != diagnostic.CodeTimeout || structured.Summary != "BMC power operation timed out" {
		t.Fatalf("State() diagnostic = %#v, want BMC timeout", structured)
	}
	want := "BMC power operation timed out\n" +
		"  configured timeout: 20ms\n" +
		"  system error: context deadline exceeded"
	if err.Error() != want {
		t.Fatalf("State() error = %q, want %q", err, want)
	}
}

func TestPowerBrokerTargetLockAcquisitionObservesCancellation(t *testing.T) {
	broker := &PowerBroker{}
	release, err := broker.acquireTarget(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := broker.acquireTarget(ctx, "target-id"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquireTarget() error = %v, want deadline exceeded", err)
	}
}

func TestServerKeepsPowerExecutorIndependentFromCommandRunner(t *testing.T) {
	server := NewServer(nil)
	executor := &recordingPowerExecutor{}
	server.SetPowerExecutor(executor)
	server.SetCommandRunner(func(context.Context, CommandInvocation) (int, error) {
		t.Fatal("BMC request entered the CLI runner")
		return 1, nil
	})
	power := server.Power.(*PowerService)
	broker := power.Broker.(*PowerBroker)
	if broker.Executor != executor {
		t.Fatalf("power executor = %#v, want configured application executor", broker.Executor)
	}
	if err := broker.Executor.Apply(t.Context(), "/state", "target-id", "ForceOff", vmdconfig.Default()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(executor.actions, []string{"target-id:ForceOff"}) {
		t.Fatalf("power actions = %#v", executor.actions)
	}
	server.SetCommandRunner(nil)
	if broker.Executor != executor {
		t.Fatal("removing the CLI runner removed BMC application operations")
	}
}

func TestPowerBrokerForceOffDoesNotRequireTransitionalInspection(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	if _, err := store.Update(t.Context(), "target-id", func(machine *domain.Machine) error {
		machine.State = domain.MachineStopped
		machine.Runtime.Phase = domain.RuntimeCleaning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	executor := &recordingPowerExecutor{
		inspectErrors: map[string]error{"target-id": errors.New("target is transitioning")},
	}
	broker.Executor = executor
	if err := broker.executePowerAction(t.Context(), resolved, domain.PowerActionForceOff); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(executor.actions, []string{"target-id:ForceOff"}) {
		t.Fatalf("power actions = %#v", executor.actions)
	}
}
