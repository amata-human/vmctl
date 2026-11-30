// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic, stateful QEMU implementation for
// application and CLI integration tests. It never starts a host process.
package dryrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/qemu"
)

type EffectPoint string

const (
	BeforeEffect EffectPoint = "before"
	AfterEffect  EffectPoint = "after"
)

type Fault struct {
	Operation  qemu.Operation
	Occurrence int
	Point      EffectPoint
	Err        error
}

type Machine struct {
	Request      qemu.StartRequest
	Runtime      qemu.Runtime
	State        qemu.RuntimeState
	PortForwards []qemu.PortForward
	NICBackends  map[string]struct{}
}

type Client struct {
	mu         sync.Mutex
	runtimeDir string
	now        time.Time
	nextBoot   int
	nextStart  uint64
	actions    []qemu.Action
	machines   map[string]Machine
	faults     []Fault
	calls      map[qemu.Operation]int
}

var _ qemu.Client = (*Client)(nil)
var _ qemu.StartPlanner = (*Client)(nil)

func (c *Client) DiscoverRuntimes(ctx context.Context, machineID string) ([]qemu.RuntimeDiscovery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	machine, ok := c.machines[machineID]
	if !ok || machine.State == qemu.RuntimeStopped {
		return nil, nil
	}
	return []qemu.RuntimeDiscovery{{Runtime: machine.Runtime, Alive: true, LaunchPresent: true}}, nil
}

func New(runtimeDir string) *Client {
	return &Client{
		runtimeDir: runtimeDir,
		now:        time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		nextStart:  5000,
		machines:   make(map[string]Machine),
		calls:      make(map[qemu.Operation]int),
	}
}

func (c *Client) AddFault(fault Fault) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fault.Occurrence < 1 {
		fault.Occurrence = 1
	}
	if fault.Point == "" {
		fault.Point = BeforeEffect
	}
	if fault.Err == nil {
		fault.Err = errors.New("injected QEMU failure")
	}
	c.faults = append(c.faults, fault)
}

func (c *Client) Actions() []qemu.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]qemu.Action(nil), c.actions...)
}

func (c *Client) Machines() map[string]Machine {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]Machine, len(c.machines))
	for id, machine := range c.machines {
		machine.Request.NICs = append([]qemu.NIC(nil), machine.Request.NICs...)
		machine.PortForwards = append([]qemu.PortForward(nil), machine.PortForwards...)
		machine.NICBackends = cloneSet(machine.NICBackends)
		result[id] = machine
	}
	return result
}

func cloneSet(source map[string]struct{}) map[string]struct{} {
	result := make(map[string]struct{}, len(source))
	for value := range source {
		result[value] = struct{}{}
	}
	return result
}

func (c *Client) PlanStart(ctx context.Context, request qemu.StartRequest) (qemu.Runtime, error) {
	var err error
	request, err = qemu.PlanHardware(request)
	if err != nil {
		return qemu.Runtime{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return qemu.Runtime{}, err
	}
	c.nextBoot++
	directory := runtimeDirectory(c.runtimeDir, request.ID, request.Generation)
	runtime := qemu.Runtime{
		Generation:  request.Generation,
		Hardware:    request.Hardware,
		Accelerator: request.Accelerator,
		BootID:      fmt.Sprintf("dry-boot-%d", c.nextBoot),
		PIDFile:     filepath.Join(directory, "qemu.pid"), QMPPath: filepath.Join(directory, "qmp.sock"),
		LogPath: filepath.Join(directory, "qemu.log"), SerialPath: filepath.Join(directory, "serial.log"),
		ConsolePath: filepath.Join(directory, "console.sock"),
	}
	if qemu.SupportsNetworkHotplug(request) {
		runtime.NetworkTopologyVersion = qemu.NetworkTopologyVersion
	}
	if request.GuestAgent {
		runtime.GuestAgentPath = filepath.Join(directory, "guest-agent.sock")
	}
	return runtime, nil
}

func (c *Client) OpenSerial(target qemu.Target) (io.ReadCloser, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.machines[target.ID]; !ok {
		return nil, fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
	}
	return io.NopCloser(strings.NewReader("")), nil
}

func (c *Client) ObserveProcess(ctx context.Context, target qemu.Target) (qemu.ProcessObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return qemu.ProcessObservation{}, err
	}
	machine, ok := c.machines[target.ID]
	if !ok || machine.State == qemu.RuntimeStopped {
		return qemu.ProcessObservation{}, nil
	}
	return qemu.ProcessObservation{
		Alive: true, PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID,
	}, nil
}

func (c *Client) ObserveLaunch(ctx context.Context, target qemu.Target) (qemu.LaunchObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return qemu.LaunchObservation{}, err
	}
	machine, ok := c.machines[target.ID]
	return qemu.LaunchObservation{Present: ok && machine.State != qemu.RuntimeStopped}, nil
}

func (c *Client) Start(ctx context.Context, request qemu.StartRequest) (qemu.Runtime, error) {
	var planErr error
	request, planErr = qemu.PlanHardware(request)
	if planErr != nil {
		return qemu.Runtime{}, planErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return qemu.Runtime{}, err
	}
	fault := c.begin(qemu.OperationStart, request.ID, nil)
	return action.DoValue(ctx, qemu.DescribeOperation(qemu.OperationStart), func() (qemu.Runtime, error) {
		if err := fault.at(BeforeEffect); err != nil {
			return qemu.Runtime{}, err
		}
		if current, ok := c.machines[request.ID]; ok && current.State != qemu.RuntimeStopped {
			if reflect.DeepEqual(current.Request, request) {
				return current.Runtime, nil
			}
			return qemu.Runtime{}, fmt.Errorf("%w: %s", qemu.ErrRuntimeAlreadyPresent, request.ID)
		}
		if request.BootID == "" {
			c.nextBoot++
			request.BootID = fmt.Sprintf("dry-boot-%d", c.nextBoot)
		}
		c.nextStart++
		directory := runtimeDirectory(c.runtimeDir, request.ID, request.Generation)
		runtime := qemu.Runtime{
			Generation:  request.Generation,
			Hardware:    request.Hardware,
			Accelerator: request.Accelerator,
			PIDFile:     filepath.Join(directory, "qemu.pid"), PID: 5000 + c.nextBoot,
			ProcessStartTime: c.nextStart, HostBootID: "dry-run-host-boot",
			QMPPath: filepath.Join(directory, "qmp.sock"),
			LogPath: filepath.Join(directory, "qemu.log"), SerialPath: filepath.Join(directory, "serial.log"),
			ConsolePath: filepath.Join(directory, "console.sock"),
			BootID:      request.BootID,
		}
		if qemu.SupportsNetworkHotplug(request) {
			runtime.NetworkTopologyVersion = qemu.NetworkTopologyVersion
			runtime.Hardware = request.Hardware
		}
		if request.GuestAgent {
			runtime.GuestAgentPath = filepath.Join(directory, "guest-agent.sock")
		}
		backends := make(map[string]struct{}, len(request.NICs))
		for _, nic := range request.NICs {
			backends[nic.NetdevID] = struct{}{}
		}
		if request.BootOnceVolumeID != "" || request.BeforeGuestStart != nil {
			if request.BeforeGuestStart == nil {
				return qemu.Runtime{}, errors.New("media boot requires a durable execution gate")
			}
			if err := request.BeforeGuestStart(ctx); err != nil {
				return qemu.Runtime{}, err
			}
			request.BeforeGuestStart = nil
		}
		c.machines[request.ID] = Machine{
			Request: request, Runtime: runtime, State: qemu.RuntimeRunning,
			PortForwards: append([]qemu.PortForward(nil), request.PortForwards...),
			NICBackends:  backends,
		}
		return runtime, fault.at(AfterEffect)
	})
}

func runtimeDirectory(root, machineID, generation string) string {
	directory := filepath.Join(root, machineID)
	if generation != "" && generation != "legacy" {
		directory = filepath.Join(directory, generation)
	}
	return directory
}

func (c *Client) Stop(ctx context.Context, target qemu.Target) error {
	return c.transition(ctx, qemu.OperationStop, target, []qemu.RuntimeState{qemu.RuntimeRunning, qemu.RuntimePaused}, qemu.RuntimeStopped)
}

func (c *Client) Kill(ctx context.Context, target qemu.Target) error {
	return c.transition(ctx, qemu.OperationKill, target, []qemu.RuntimeState{qemu.RuntimeRunning, qemu.RuntimePaused}, qemu.RuntimeStopped)
}

func (c *Client) Pause(ctx context.Context, target qemu.Target) error {
	return c.transition(ctx, qemu.OperationPause, target, []qemu.RuntimeState{qemu.RuntimeRunning}, qemu.RuntimePaused)
}

func (c *Client) Resume(ctx context.Context, target qemu.Target) error {
	return c.transition(ctx, qemu.OperationResume, target, []qemu.RuntimeState{qemu.RuntimePaused}, qemu.RuntimeRunning)
}

func (c *Client) AttachNIC(ctx context.Context, target qemu.Target, nic qemu.NIC) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.beginNIC(qemu.OperationAttachNIC, target.ID, nic)
	return action.Do(ctx, qemu.DescribeOperation(qemu.OperationAttachNIC), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		machine, ok := c.machines[target.ID]
		if !ok || machine.State != qemu.RuntimeRunning {
			return fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
		}
		for _, existing := range machine.Request.NICs {
			if existing.DeviceID == nic.DeviceID || existing.NetdevID == nic.NetdevID {
				return fmt.Errorf("%w: NIC %s", qemu.ErrRuntimeAlreadyPresent, nic.DeviceID)
			}
		}
		machine.Request.NICs = append(machine.Request.NICs, nic)
		if machine.NICBackends == nil {
			machine.NICBackends = make(map[string]struct{})
		}
		machine.NICBackends[nic.NetdevID] = struct{}{}
		c.machines[target.ID] = machine
		return fault.at(AfterEffect)
	})
}

func (c *Client) SetNICLink(ctx context.Context, target qemu.Target, deviceID string, up bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.beginNIC(qemu.OperationSetNICLink, target.ID, qemu.NIC{DeviceID: deviceID, LinkDown: !up})
	if err := fault.at(BeforeEffect); err != nil {
		return err
	}
	machine, ok := c.machines[target.ID]
	if !ok || machine.State == qemu.RuntimeStopped || machine.Runtime.BootID != target.Runtime.BootID {
		return fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
	}
	for i := range machine.Request.NICs {
		if machine.Request.NICs[i].DeviceID == deviceID {
			machine.Request.NICs[i].LinkDown = !up
			c.machines[target.ID] = machine
			return fault.at(AfterEffect)
		}
	}
	return fmt.Errorf("%w: NIC %s", qemu.ErrRuntimeNotFound, deviceID)
}

func (c *Client) ObserveNIC(ctx context.Context, target qemu.Target, nic qemu.NIC) (qemu.NICObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return qemu.NICObservation{}, err
	}
	fault := c.beginNIC(qemu.OperationObserveNIC, target.ID, nic)
	if err := fault.at(BeforeEffect); err != nil {
		return qemu.NICObservation{}, err
	}
	machine, ok := c.machines[target.ID]
	if !ok || machine.State == qemu.RuntimeStopped {
		return qemu.NICObservation{}, fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
	}
	for _, existing := range machine.Request.NICs {
		if existing.DeviceID == nic.DeviceID {
			return qemu.NICObservation{DevicePresent: true, NetdevID: existing.NetdevID}, fault.at(AfterEffect)
		}
	}
	return qemu.NICObservation{}, fault.at(AfterEffect)
}

func (c *Client) RemoveNICBackend(ctx context.Context, target qemu.Target, nic qemu.NIC) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.beginNIC(qemu.OperationRemoveNICBackend, target.ID, nic)
	return action.Do(ctx, qemu.DescribeOperation(qemu.OperationRemoveNICBackend), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		machine, ok := c.machines[target.ID]
		if !ok || machine.State == qemu.RuntimeStopped {
			return fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
		}
		for _, existing := range machine.Request.NICs {
			if existing.NetdevID == nic.NetdevID {
				return fmt.Errorf("%w: NIC backend %s is still referenced", qemu.ErrRuntimeAlreadyPresent, nic.NetdevID)
			}
		}
		delete(machine.NICBackends, nic.NetdevID)
		c.machines[target.ID] = machine
		return fault.at(AfterEffect)
	})
}

func (c *Client) transition(ctx context.Context, operation qemu.Operation, target qemu.Target, allowed []qemu.RuntimeState, result qemu.RuntimeState) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(operation, target.ID, nil)
	return action.Do(ctx, qemu.DescribeOperation(operation), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		machine, ok := c.machines[target.ID]
		if !ok {
			return fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
		}
		if machine.State == result {
			return fault.at(AfterEffect)
		}
		valid := false
		for _, state := range allowed {
			valid = valid || machine.State == state
		}
		if !valid {
			return fmt.Errorf("%w: %s is %s", qemu.ErrInvalidTransition, target.ID, machine.State)
		}
		machine.State = result
		c.machines[target.ID] = machine
		return fault.at(AfterEffect)
	})
}

func (c *Client) PublishPort(ctx context.Context, target qemu.Target, forward qemu.PortForward) error {
	return c.forward(ctx, qemu.OperationPublishPort, target, forward, true)
}

func (c *Client) UnpublishPort(ctx context.Context, target qemu.Target, forward qemu.PortForward) error {
	return c.forward(ctx, qemu.OperationUnpublishPort, target, forward, false)
}

func (c *Client) forward(ctx context.Context, operation qemu.Operation, target qemu.Target, forward qemu.PortForward, add bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(operation, target.ID, &forward)
	return action.Do(ctx, qemu.DescribeOperation(operation), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		machine, ok := c.machines[target.ID]
		if !ok || machine.State == qemu.RuntimeStopped {
			return fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
		}
		index := forwardIndex(machine.PortForwards, forward)
		if add && index < 0 {
			machine.PortForwards = append(machine.PortForwards, forward)
			sort.Slice(machine.PortForwards, func(i, j int) bool {
				if machine.PortForwards[i].HostPort != machine.PortForwards[j].HostPort {
					return machine.PortForwards[i].HostPort < machine.PortForwards[j].HostPort
				}
				return machine.PortForwards[i].Protocol < machine.PortForwards[j].Protocol
			})
		}
		if !add && index >= 0 {
			machine.PortForwards = append(machine.PortForwards[:index], machine.PortForwards[index+1:]...)
		}
		c.machines[target.ID] = machine
		return fault.at(AfterEffect)
	})
}

func (c *Client) PortForwardPresent(ctx context.Context, target qemu.Target, forward qemu.PortForward) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	machine, ok := c.machines[target.ID]
	if !ok || machine.State == qemu.RuntimeStopped {
		return false, fmt.Errorf("%w: %s", qemu.ErrRuntimeNotFound, target.ID)
	}
	return forwardIndex(machine.PortForwards, forward) >= 0, nil
}

func (c *Client) RuntimeState(ctx context.Context, target qemu.Target) (qemu.RuntimeState, error) {
	observation, err := c.Observe(ctx, target)
	return observation.State, err
}

func (c *Client) Observe(ctx context.Context, target qemu.Target) (qemu.Observation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return qemu.Observation{}, err
	}
	fault := c.begin(qemu.OperationObserve, target.ID, nil)
	if err := fault.at(BeforeEffect); err != nil {
		return qemu.Observation{}, err
	}
	machine, ok := c.machines[target.ID]
	if !ok {
		return qemu.Observation{State: qemu.RuntimeStopped}, fault.at(AfterEffect)
	}
	return qemu.Observation{State: machine.State}, fault.at(AfterEffect)
}

type selectedFault struct {
	fault Fault
	found bool
}

func (f selectedFault) at(point EffectPoint) error {
	if f.found && f.fault.Point == point {
		return f.fault.Err
	}
	return nil
}

func (c *Client) begin(operation qemu.Operation, machineID string, forward *qemu.PortForward) selectedFault {
	c.calls[operation]++
	sequence := len(c.actions) + 1
	action := qemu.Action{Sequence: sequence, Operation: operation, MachineID: machineID, At: c.now.Add(time.Duration(sequence) * time.Second)}
	if forward != nil {
		copy := *forward
		action.Forward = &copy
	}
	c.actions = append(c.actions, action)
	for _, fault := range c.faults {
		if fault.Operation == operation && fault.Occurrence == c.calls[operation] {
			return selectedFault{fault: fault, found: true}
		}
	}
	return selectedFault{}
}

func (c *Client) beginNIC(operation qemu.Operation, machineID string, nic qemu.NIC) selectedFault {
	c.calls[operation]++
	sequence := len(c.actions) + 1
	copy := nic
	c.actions = append(c.actions, qemu.Action{
		Sequence: sequence, Operation: operation, MachineID: machineID,
		NIC: &copy, At: c.now.Add(time.Duration(sequence) * time.Second),
	})
	for _, fault := range c.faults {
		if fault.Operation == operation && fault.Occurrence == c.calls[operation] {
			return selectedFault{fault: fault, found: true}
		}
	}
	return selectedFault{}
}

func forwardIndex(values []qemu.PortForward, want qemu.PortForward) int {
	for index, value := range values {
		if value == want {
			return index
		}
	}
	return -1
}

func (c *Client) FinishStart(ctx context.Context, request qemu.StartRequest, runtime qemu.Runtime) error {
	if request.BeforeGuestStart != nil {
		if err := request.BeforeGuestStart(ctx); err != nil {
			return err
		}
	}
	return c.Resume(ctx, qemu.Target{ID: request.ID, Name: request.Name, Runtime: runtime})
}
