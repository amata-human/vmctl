// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/passt"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/logging"
)

func (c *Live) Stop(ctx context.Context, target Target) error {
	arguments := []any{"machine", target.Name, "machine_id", target.ID, "pid_file", target.Runtime.PIDFile}
	arguments = append(arguments, logging.ProcessIdentity("saved", target.Runtime.PID, target.Runtime.ProcessStartTime, target.Runtime.HostBootID)...)
	logging.Debug(ctx, "graceful QEMU stop requested", arguments...)
	if err := c.control(ctx, target, "request shutdown", "system_powerdown"); err != nil {
		return err
	}
	wait := invocation.ShutdownWait(ctx)
	if err := c.waitForExit(wait, target.Runtime); err != nil {
		if !errors.Is(err, context.Canceled) || !errors.Is(context.Cause(wait), invocation.ErrShutdownWaitInterrupted) {
			return &WaitError{Mode: "graceful", PIDFile: target.Runtime.PIDFile, Cause: err}
		}
		// An exit racing the wake still needs the normal TPM and egress cleanup.
		_, alive, observeErr := c.observeRuntimeProcess(target.Runtime)
		if observeErr != nil {
			return &WaitError{Mode: "graceful", PIDFile: target.Runtime.PIDFile, Cause: observeErr}
		}
		if alive {
			return &WaitError{Mode: "graceful", PIDFile: target.Runtime.PIDFile, Cause: err}
		}
	}
	logging.Debug(ctx, "graceful QEMU stop completed", "machine", target.Name, "machine_id", target.ID, "pid_file", target.Runtime.PIDFile)
	return c.CleanupExitedRuntime(ctx, target)
}

func (c *Live) Kill(ctx context.Context, target Target) error {
	arguments := []any{"machine", target.Name, "machine_id", target.ID, "pid_file", target.Runtime.PIDFile}
	arguments = append(arguments, logging.ProcessIdentity("saved", target.Runtime.PID, target.Runtime.ProcessStartTime, target.Runtime.HostBootID)...)
	logging.Debug(ctx, "forced QEMU stop requested", arguments...)
	if err := c.control(ctx, target, "force stop", "quit"); err != nil {
		return err
	}
	if err := c.waitForExit(ctx, target.Runtime); err != nil {
		return &WaitError{Mode: "forced", PIDFile: target.Runtime.PIDFile, Cause: err}
	}
	logging.Debug(ctx, "forced QEMU stop completed", "machine", target.Name, "machine_id", target.ID, "pid_file", target.Runtime.PIDFile)
	return c.CleanupExitedRuntime(ctx, target)
}

// CleanupExitedRuntime releases sidecars for the confirmed-exited generation.
func (c *Live) CleanupExitedRuntime(ctx context.Context, target Target) error {
	if target.Runtime.QMPPath != "" {
		if err := c.stopTPMEmulator(ctx, filepath.Dir(target.Runtime.QMPPath)); err != nil {
			return err
		}
	}
	if c.Egress != nil {
		return c.Egress.Stop(ctx, filepath.Dir(target.Runtime.QMPPath))
	}
	return nil
}

func (c *Live) Pause(ctx context.Context, target Target) error {
	return c.control(ctx, target, "freeze", "stop")
}

func (c *Live) Resume(ctx context.Context, target Target) error {
	return c.control(ctx, target, "resume", "cont")
}

func (c *Live) SetNICLink(ctx context.Context, target Target, deviceID string, up bool) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	return c.setLink(ctx, target.Runtime.QMPPath, deviceID, up)
}

func (c *Live) setLink(ctx context.Context, socket, deviceID string, up bool) error {
	monitor, ok := c.monitor().(NICLinkMonitor)
	if !ok {
		return &ControlError{Operation: "set network link", Socket: socket, Cause: errors.New("QMP monitor does not support changing network link state")}
	}
	if err := action.Do(ctx, DescribeOperation(OperationSetNICLink), func() error {
		return monitor.SetNICLink(ctx, socket, deviceID, up)
	}); err != nil {
		return &ControlError{Operation: "set network link", Socket: socket, Cause: err}
	}
	return nil
}

func (c *Live) AttachNIC(ctx context.Context, target Target, nic NIC) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	monitor, ok := c.monitor().(NICMonitor)
	if !ok {
		return &ControlError{Operation: "attach network interface", Socket: target.Runtime.QMPPath, Cause: errors.New("QMP monitor does not support network attachment")}
	}
	if err := action.Do(ctx, DescribeOperation(OperationAttachNIC), func() error {
		return monitor.AttachNIC(ctx, target.Runtime.QMPPath, nic)
	}); err != nil {
		return &ControlError{Operation: "attach network interface", Socket: target.Runtime.QMPPath, Cause: err}
	}
	return nil
}

func (c *Live) ObserveNIC(ctx context.Context, target Target, nic NIC) (NICObservation, error) {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return NICObservation{}, err
	}
	monitor, ok := c.monitor().(NICObservationMonitor)
	if !ok {
		return NICObservation{}, &ControlError{Operation: "inspect network interface", Socket: target.Runtime.QMPPath, Cause: errors.New("QMP monitor does not support network observation")}
	}
	observation, err := action.DoValue(ctx, DescribeOperation(OperationObserveNIC), func() (NICObservation, error) {
		return monitor.ObserveNIC(ctx, target.Runtime.QMPPath, nic)
	})
	if err != nil {
		return NICObservation{}, &ControlError{Operation: "inspect network interface", Socket: target.Runtime.QMPPath, Cause: err}
	}
	return observation, nil
}

func (c *Live) RemoveNICBackend(ctx context.Context, target Target, nic NIC) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	monitor, ok := c.monitor().(NICBackendMonitor)
	if !ok {
		return &ControlError{Operation: "remove network backend", Socket: target.Runtime.QMPPath, Cause: errors.New("QMP monitor does not support network backend cleanup")}
	}
	if err := action.Do(ctx, DescribeOperation(OperationRemoveNICBackend), func() error {
		return monitor.RemoveNICBackend(ctx, target.Runtime.QMPPath, nic)
	}); err != nil {
		return &ControlError{Operation: "remove network backend", Socket: target.Runtime.QMPPath, Cause: err}
	}
	return nil
}

func (c *Live) control(ctx context.Context, target Target, operation, command string) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	description := "send QEMU control command"
	switch command {
	case "system_powerdown":
		description = DescribeOperation(OperationStop)
	case "quit":
		description = DescribeOperation(OperationKill)
	case "stop":
		description = DescribeOperation(OperationPause)
	case "cont":
		description = DescribeOperation(OperationResume)
	}
	if err := action.Do(ctx, description, func() error {
		return c.monitor().Execute(ctx, target.Runtime.QMPPath, command)
	}); err != nil {
		return &ControlError{Operation: operation, Socket: target.Runtime.QMPPath, Cause: err}
	}
	return nil
}

func (c *Live) PublishPort(ctx context.Context, target Target, forward PortForward) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	if c.Egress != nil {
		directory := filepath.Dir(target.Runtime.QMPPath)
		managed, err := c.Egress.Managed(directory)
		if err != nil {
			return err
		}
		if managed {
			return c.Egress.Update(ctx, directory, passtForward(forward), true)
		}
	}

	if strings.Contains(forward.ListenAddress, ":") {
		return &ForwardError{Operation: "publish", Forward: forward, Cause: &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "IPv6 listeners require managed passt egress",
			Hint: "stop and start the machine to upgrade its runtime",
		}}
	}
	command := fmt.Sprintf("hostfwd_add egress %s:%s:%d-:%d", forward.Protocol, forward.ListenAddress, forward.HostPort, forward.GuestPort)
	output, err := action.DoValue(ctx, DescribeOperation(OperationPublishPort), func() (string, error) {
		return c.monitor().HumanMonitorCommand(ctx, target.Runtime.QMPPath, command)
	})
	if err != nil {
		return &ControlError{Operation: "publish port", Socket: target.Runtime.QMPPath, Cause: err}
	}
	if strings.TrimSpace(output) != "" {
		return &ForwardError{Operation: "publish", Forward: forward, Output: strings.TrimSpace(output), Cause: errors.New("QEMU rejected port publication")}
	}
	return nil
}

func (c *Live) UnpublishPort(ctx context.Context, target Target, forward PortForward) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	if c.Egress != nil {
		directory := filepath.Dir(target.Runtime.QMPPath)
		managed, err := c.Egress.Managed(directory)
		if err != nil {
			return err
		}
		if managed {
			return c.Egress.Update(ctx, directory, passtForward(forward), false)
		}
	}

	if strings.Contains(forward.ListenAddress, ":") {
		return &ForwardError{Operation: "unpublish", Forward: forward, Cause: errors.New("legacy QEMU egress has no IPv6 listeners")}
	}
	command := fmt.Sprintf("hostfwd_remove egress %s:%s:%d", forward.Protocol, forward.ListenAddress, forward.HostPort)
	output, err := action.DoValue(ctx, DescribeOperation(OperationUnpublishPort), func() (string, error) {
		return c.monitor().HumanMonitorCommand(ctx, target.Runtime.QMPPath, command)
	})
	if err != nil {
		return &ControlError{Operation: "remove port publication", Socket: target.Runtime.QMPPath, Cause: err}
	}
	normalized := strings.ToLower(strings.TrimSpace(output))
	if normalized != "" && !strings.Contains(normalized, "removed") {
		return &ForwardError{Operation: "unpublish", Forward: forward, Output: strings.TrimSpace(output), Cause: errors.New("QEMU rejected port publication removal")}
	}
	return nil
}

func passtForwards(forwards []PortForward) []passt.Forward {
	result := make([]passt.Forward, 0, len(forwards))
	for _, forward := range forwards {
		result = append(result, passtForward(forward))
	}
	return result
}

func passtForward(f PortForward) passt.Forward {
	return passt.Forward{Protocol: f.Protocol, ListenAddress: f.ListenAddress, HostPort: f.HostPort, GuestPort: f.GuestPort}
}

// ReconcileTransport never revives networking for a dead or replaced VM.
func (c *Live) ReconcileTransport(ctx context.Context, target Target, forwards []PortForward) error {
	if !runtimeProcessIdentityComplete(target.Runtime) {
		return &ControlError{Operation: "recover external network", Socket: target.Runtime.QMPPath, Cause: errors.New("saved QEMU process identity is incomplete")}
	}
	observed, alive, err := c.observeRuntimeProcess(target.Runtime)
	if err != nil {
		return err
	}
	if !alive {
		return nil
	}
	if !runtimeProcessIdentityMatches(target.Runtime, observed) {
		return processIdentityError(target.Runtime, observed)
	}
	if transport, ok := c.Egress.(interface {
		Ensure(context.Context, string, []passt.Forward) error
	}); ok {
		return transport.Ensure(ctx, filepath.Dir(target.Runtime.QMPPath), passtForwards(forwards))
	}
	return nil
}
