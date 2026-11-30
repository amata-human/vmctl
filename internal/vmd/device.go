// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type deviceScope struct {
	attachment deviceipc.Attachment
	device     domain.VirtualDevice
	source     domain.DevicePort
	config     vmdconfig.VMDConfig
	watch      *deviceWatch
}

// serveDevice runs on the same authenticated socket as CLI requests. A reader
// detects host exit even while a power request is waiting for a machine claim.
// Events use a separate worker, so neither QMP nor a lifecycle lock waits on
// device callbacks. All workers are joined before the connection is released.
func (s *Server) serveDevice(ctx context.Context, conn *net.UnixConn, attachment deviceipc.Attachment) (returnErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	interrupt := deviceipc.Interrupt(ctx, conn)
	defer func() { returnErr = errors.Join(returnErr, interrupt()) }()
	wire := deviceipc.New(conn)
	requests := make(chan deviceipc.Message, 1)
	readDone := make(chan error, 1)
	go func() {
		defer cancel()
		for {
			m, err := wire.Receive()
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, io.EOF) {
					err = nil
				}
				readDone <- err
				return
			}
			select {
			case requests <- m:
			case <-ctx.Done():
				readDone <- nil
				return
			}
		}
	}()
	defer func() { cancel(); returnErr = errors.Join(returnErr, <-readDone) }()
	scope, err := s.attachDevice(ctx, attachment)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return wire.Send(deviceipc.Message{Error: deviceipc.Error(err)})
	}
	var chips, powerControl []string
	grants := make(map[string][]string)
	for _, port := range scope.device.Ports {
		grants[port.Name] = slices.Clone(port.Lifecycle)
		if scope.device.AllowsOperation(port, "console") && !slices.Contains(grants[port.Name], "console") {
			grants[port.Name] = append(grants[port.Name], "console")
		}
		if scope.device.Descriptor.Ports[port.Name].PowerControl {
			powerControl = append(powerControl, port.Name)
		}
		if scope.device.AllowsOperation(port, "ensure_on") {
			chips = append(chips, port.Name)
		}
	}
	if err := wire.Send(deviceipc.Message{Method: "attached", Chips: chips, PowerControl: powerControl, Grants: grants, Observe: scope.watch != nil}); err != nil {
		return err
	}
	if scope.watch != nil {
		sub, release := s.devices.subscribe(ctx, scope.watch)
		defer release()
		eventDone := make(chan error, 1)
		go func() {
			defer cancel()
			for {
				var event deviceipc.Message
				select {
				case <-ctx.Done():
					eventDone <- nil
					return
				case <-sub.ctx.Done():
					event = deviceipc.Message{Method: "ended", Error: deviceipc.Error(context.Cause(sub.ctx))}
				case <-scope.watch.done:
					event = deviceipc.Message{Method: "ended", Error: deviceipc.Error(scope.watch.err)}
				case e := <-sub.events:
					event = deviceipc.Message{Method: "host", Event: e}
				}
				if err := wire.Send(event); err != nil {
					eventDone <- err
					return
				}
				if event.Method == "ended" {
					eventDone <- nil
					return
				}
			}
		}()
		defer func() { cancel(); returnErr = errors.Join(returnErr, <-eventDone) }()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case request := <-requests:
			var err error
			response := deviceipc.Message{Method: request.Method}
			switch request.Method {
			case "ensure_on":
				err = s.ensureDeviceOn(ctx, scope, request.Port)
			case "reset", "power_off", "observe_state":
				response.State, err = s.controlDevice(ctx, scope, request.Port, request.Method)
			case "boot":
				return s.serveDeviceBoot(ctx, wire, scope, request, requests)
			case "console":
				return s.serveDeviceConsole(ctx, wire, conn, scope, request.Port, requests)
			default:
				err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device daemon request is unsupported"}
			}
			response.Error = deviceipc.Error(err)
			if ctx.Err() != nil {
				return nil
			}
			if err := wire.Send(response); err != nil {
				return err
			}
		}
	}
}

func (s *Server) deviceConfiguration(directory string) (vmdconfig.VMDConfig, error) {
	if s.Registry == nil || s.devices.open == nil {
		return vmdconfig.VMDConfig{}, deviceFailure("device daemon services are unavailable", nil)
	}
	directories, err := s.Registry.Directories()
	if err != nil {
		return vmdconfig.VMDConfig{}, err
	}
	if !slices.Contains(directories, directory) {
		return vmdconfig.VMDConfig{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device state directory is not registered"}
	}
	if registry, ok := s.Registry.(StateConfigurationRegistry); ok {
		return registry.Configuration(directory)
	}
	return s.Config, nil
}

func (s *Server) attachDevice(ctx context.Context, attachment deviceipc.Attachment) (_ deviceScope, returnErr error) {
	scope := deviceScope{attachment: attachment}
	if err := s.stateMu.RLock(ctx); err != nil {
		return scope, err
	}
	defer s.stateMu.RUnlock()
	config, err := s.deviceConfiguration(attachment.Directory)
	if err != nil {
		return scope, err
	}
	ctx, cancel := context.WithTimeout(ctx, config.ActionTimeout)
	defer cancel()
	scope.config = config
	store, release, err := s.devices.open(attachment.Directory, config)
	if err != nil {
		return scope, err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	scope.device, err = findDevice(ctx, store, attachment.DeviceID)
	if err != nil {
		return scope, err
	}
	// OnAttach runs during realization. Waiting on the stack and machine claims
	// observes their committed startup without polling or blocking QEMU.
	releaseStack, err := store.ClaimStackOperation(ctx, scope.device.Stack)
	if err != nil {
		return scope, err
	}
	defer func() { returnErr = errors.Join(returnErr, releaseStack()) }()
	scope.device, err = findDevice(ctx, store, attachment.DeviceID)
	if err != nil {
		return scope, err
	}
	for _, port := range scope.device.Ports {
		if port.Name == attachment.Port {
			scope.source = port
		}
	}
	if scope.source.MachineID == "" {
		return scope, devicePermission("device source attachment is unavailable")
	}
	releaseMachine, err := store.ClaimMachineOperation(ctx, scope.source.MachineID)
	if err != nil {
		return scope, err
	}
	defer func() { returnErr = errors.Join(returnErr, releaseMachine()) }()
	if err := scope.authorizeSource(ctx, store); err != nil {
		return scope, err
	}
	if slices.Contains(scope.source.Lifecycle, "observe") {
		machine, err := store.Resolve(ctx, scope.source.MachineID)
		if err != nil {
			return scope, err
		}
		scope.watch, err = s.devices.watch(ctx, attachment.Directory, machine.ID, machine.Runtime.Generation, machine.Runtime.QMPPath)
		if err != nil {
			return scope, err
		}
	}
	return scope, nil
}

func (a deviceScope) authorizeSource(ctx context.Context, store *state.Store) error {
	current, err := findDevice(ctx, store, a.device.ID)
	if err != nil {
		return err
	}
	if current.Phase != "ready" || a.device.LifecycleEpoch == "" || current.LifecycleEpoch != a.device.LifecycleEpoch {
		return devicePermission("device attachment authority was revoked")
	}
	if err := store.CheckStackActive(ctx, a.device.Stack); err != nil {
		return err
	}
	for _, p := range current.Ports {
		if p.MachineID == "" {
			return devicePermission("device attachment was removed")
		}
	}
	m, err := store.Resolve(ctx, a.source.MachineID)
	if err != nil {
		return err
	}
	if m.Runtime == nil || m.Runtime.Generation != a.attachment.Generation || m.Runtime.Phase != domain.RuntimeRunning || (m.State != domain.MachineRunning && m.State != domain.MachineFrozen) {
		return devicePermission("native device attachment is no longer running")
	}
	for _, d := range m.Devices {
		if d.DeviceID == a.device.ID && d.Port == a.source.Name && d.Policy.BindingID == a.source.BindingID {
			return nil
		}
	}
	return devicePermission("native device attachment identity changed")
}

func (s *Server) ensureDeviceOn(ctx context.Context, scope deviceScope, port string) (returnErr error) {
	if s.devices.executor == nil {
		return deviceFailure("device power executor is unavailable", nil)
	}
	return s.withDeviceGrant(ctx, scope, port, "ensure_on", func(ctx context.Context, target string, authorize func(context.Context) error, config vmdconfig.VMDConfig) error {
		return s.devices.executor.EnsureDeviceOn(ctx, scope.attachment.Directory, target, authorize, config)
	})
}

func (s *Server) withDeviceGrant(ctx context.Context, scope deviceScope, port, grant string, operation func(context.Context, string, func(context.Context) error, vmdconfig.VMDConfig) error) (returnErr error) {
	ctx, cancel := context.WithTimeout(ctx, scope.config.ActionTimeout)
	defer cancel()
	if err := s.stateMu.RLock(ctx); err != nil {
		return err
	}
	defer s.stateMu.RUnlock()
	config, err := s.deviceConfiguration(scope.attachment.Directory)
	if err != nil {
		return err
	}
	store, release, err := s.devices.open(scope.attachment.Directory, config)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	releaseStack, err := store.ClaimStackOperation(ctx, scope.device.Stack)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, releaseStack()) }()
	target, err := store.DeviceLifecyclePort(ctx, scope.device.ID, scope.device.LifecycleEpoch, port, grant)
	if err != nil {
		return err
	}
	var expected domain.DevicePort
	for _, attached := range scope.device.Ports {
		if attached.Name == port && scope.device.AllowsOperation(attached, grant) {
			expected = attached
		}
	}
	if expected.MachineID == "" || target.BindingID != expected.BindingID || target.MachineID != expected.MachineID {
		return devicePermission("device chip attachment identity changed")
	}
	// The source machine may be the machine whose lifecycle event invoked this
	// request. Its restart/stop operation already owns that machine claim, so
	// acquiring it here would deadlock the lifecycle callback against its caller.
	// Lifecycle authority is durable and the executor claims the target before
	// starting it; those checks serialize source removal with the queued start.
	return operation(ctx, target.MachineID, func(ctx context.Context) error {
		if err := scope.authorizeSource(ctx, store); err != nil {
			return err
		}
		current, err := store.DeviceLifecyclePort(ctx, scope.device.ID, scope.device.LifecycleEpoch, port, grant)
		if err != nil {
			return err
		}
		if current.BindingID != target.BindingID || current.MachineID != target.MachineID {
			return devicePermission("device chip attachment identity changed")
		}
		return nil
	}, config)
}

func findDevice(ctx context.Context, store *state.Store, id string) (domain.VirtualDevice, error) {
	devices, err := store.ListDevices(ctx)
	if err != nil {
		return domain.VirtualDevice{}, err
	}
	for _, d := range devices {
		if d.ID == id {
			return d, nil
		}
	}
	return domain.VirtualDevice{}, devicePermission("device attachment is unavailable")
}
func devicePermission(summary string) error {
	return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: summary}
}
