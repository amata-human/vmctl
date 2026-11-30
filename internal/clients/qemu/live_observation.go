// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/logging"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
)

func (c *Live) Observe(ctx context.Context, target Target) (Observation, error) {
	_, alive, err := c.observeRuntimeProcess(target.Runtime)
	if err != nil {
		return Observation{}, err
	}
	logging.Debug(ctx, "QEMU PID liveness observed", "machine", target.Name, "machine_id", target.ID, "pid_file", target.Runtime.PIDFile, "alive", alive)
	if alive {
		if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
			return Observation{}, err
		}
		return Observation{State: RuntimeRunning}, nil
	}
	if c.Egress != nil && target.Runtime.QMPPath != "" {
		if err := c.Egress.Stop(ctx, filepath.Dir(target.Runtime.QMPPath)); err != nil {
			return Observation{}, err
		}
	}
	return Observation{State: RuntimeStopped}, nil
}

func (c *Live) ObserveProcess(ctx context.Context, target Target) (ProcessObservation, error) {
	if err := ctx.Err(); err != nil {
		return ProcessObservation{}, err
	}
	identity, alive, err := c.observeRuntimeProcess(target.Runtime)
	if err != nil {
		return ProcessObservation{}, err
	}
	arguments := []any{"machine", target.Name, "machine_id", target.ID, "pid_file", target.Runtime.PIDFile, "alive", alive}
	arguments = append(arguments, logging.ProcessIdentity("observed", identity.PID, identity.StartTime, identity.HostBootID)...)
	logging.Debug(ctx, "QEMU process identity observed", arguments...)
	if !alive && c.Egress != nil && target.Runtime.QMPPath != "" {
		if err := c.Egress.Stop(ctx, filepath.Dir(target.Runtime.QMPPath)); err != nil {
			return ProcessObservation{}, err
		}
	}
	return ProcessObservation{Alive: alive, PID: identity.PID, StartTime: identity.StartTime, HostBootID: identity.HostBootID}, nil
}

func (c *Live) waitForExit(ctx context.Context, runtime Runtime) error {
	if !runtimeProcessIdentityComplete(runtime) || c.InspectIdentity == nil {
		return c.process().Wait(ctx, runtime.PIDFile)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, alive, err := c.observeRuntimeProcess(runtime)
		if err != nil {
			return err
		}
		if !alive {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for QEMU process %d: %w", runtime.PID, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (c *Live) observeRuntimeProcess(runtime Runtime) (runtimeprocess.Identity, bool, error) {
	inspectPIDFile := c.InspectProcess
	if inspectPIDFile == nil {
		inspectPIDFile = InspectProcess
	}
	if !runtimeProcessIdentityComplete(runtime) || c.InspectIdentity == nil {
		return inspectPIDFile(runtime.PIDFile)
	}

	observedSaved, savedAlive, err := c.observeSavedProcessIdentity(runtime)
	if err != nil {
		return runtimeprocess.Identity{}, false, err
	}
	observedPIDFile, pidFileAlive, err := inspectPIDFile(runtime.PIDFile)
	if err != nil {
		return runtimeprocess.Identity{}, false, err
	}
	if pidFileAlive && !runtimeProcessIdentityMatches(runtime, observedPIDFile) {
		return runtimeprocess.Identity{}, false, processIdentityError(runtime, observedPIDFile)
	}
	if savedAlive {
		return observedSaved, true, nil
	}
	if pidFileAlive {
		return observedPIDFile, true, nil
	}
	return runtimeprocess.Identity{}, false, nil
}

func (c *Live) observeSavedProcessIdentity(runtime Runtime) (runtimeprocess.Identity, bool, error) {
	observed, err := c.InspectIdentity(runtime.PID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return runtimeprocess.Identity{}, false, nil
		}
		return runtimeprocess.Identity{}, false, fmt.Errorf("inspect saved QEMU process identity: %w", err)
	}
	if !runtimeProcessIdentityMatches(runtime, observed) || processIdentityExited(observed) {
		return observed, false, nil
	}
	return observed, true, nil
}

func runtimeProcessIdentityComplete(runtime Runtime) bool {
	return runtime.PID > 0 && runtime.ProcessStartTime > 0 && strings.TrimSpace(runtime.HostBootID) != ""
}

func runtimeProcessIdentityMatches(runtime Runtime, observed runtimeprocess.Identity) bool {
	return runtime.PID == observed.PID && runtime.ProcessStartTime == observed.StartTime && runtime.HostBootID == observed.HostBootID
}

func processIdentityExited(identity runtimeprocess.Identity) bool {
	return identity.State == 'Z' || identity.State == 'X' || identity.State == 'x'
}

func processIdentityError(runtime Runtime, observed runtimeprocess.Identity) error {
	return &ProcessIdentityError{
		SavedPID: runtime.PID, SavedStartTime: runtime.ProcessStartTime, SavedHostBootID: runtime.HostBootID,
		ObservedPID: observed.PID, ObservedStartTime: observed.StartTime, ObservedHostBootID: observed.HostBootID,
	}
}

func (c *Live) ObserveLaunch(ctx context.Context, target Target) (LaunchObservation, error) {
	present, err := FindLaunchProcess(ctx, target)
	return LaunchObservation{Present: present}, err
}

func (c *Live) validateSavedProcessIdentity(ctx context.Context, runtime Runtime) error {
	if c.InspectProcess == nil || runtime.PID < 1 || runtime.ProcessStartTime == 0 || runtime.HostBootID == "" {
		arguments := []any{"pid_file", runtime.PIDFile, "complete", false}
		arguments = append(arguments, logging.ProcessIdentity("saved", runtime.PID, runtime.ProcessStartTime, runtime.HostBootID)...)
		logging.Debug(ctx, "saved QEMU process identity validation skipped", arguments...)
		return nil
	}
	observed, alive, err := c.InspectProcess(runtime.PIDFile)
	if err != nil {
		return fmt.Errorf("inspect QEMU process identity: %w", err)
	}
	arguments := []any{"pid_file", runtime.PIDFile, "alive", alive}
	arguments = append(arguments, logging.ProcessIdentity("saved", runtime.PID, runtime.ProcessStartTime, runtime.HostBootID)...)
	arguments = append(arguments, logging.ProcessIdentity("observed", observed.PID, observed.StartTime, observed.HostBootID)...)
	if !alive {
		logging.Debug(ctx, "saved QEMU process identity validation observed stopped runtime", arguments...)
		return nil
	}
	if observed.PID == runtime.PID && observed.StartTime == runtime.ProcessStartTime && observed.HostBootID == runtime.HostBootID {
		logging.Debug(ctx, "saved QEMU process identity matched", arguments...)
		return nil
	}
	logging.Debug(ctx, "saved QEMU process identity mismatched", arguments...)
	return &ProcessIdentityError{
		SavedPID: runtime.PID, SavedStartTime: runtime.ProcessStartTime, SavedHostBootID: runtime.HostBootID,
		ObservedPID: observed.PID, ObservedStartTime: observed.StartTime, ObservedHostBootID: observed.HostBootID,
	}
}

func (c *Live) RuntimeState(ctx context.Context, target Target) (RuntimeState, error) {
	observation, err := c.Observe(ctx, target)
	if err != nil || observation.State == RuntimeStopped {
		return observation.State, err
	}
	monitor, ok := c.monitor().(StatusMonitor)
	if !ok {
		return "", &ControlError{Operation: "observe guest execution", Socket: target.Runtime.QMPPath, Cause: errors.New("QMP status observation is unavailable")}
	}
	return monitor.Status(ctx, target.Runtime.QMPPath)
}

func (c *Live) PortForwardPresent(ctx context.Context, target Target, forward PortForward) (bool, error) {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return false, err
	}
	if c.Egress != nil {
		directory := filepath.Dir(target.Runtime.QMPPath)
		managed, err := c.Egress.Managed(directory)
		if err != nil {
			return false, err
		}
		if managed {
			return c.Egress.Present(ctx, directory, passtForward(forward))
		}
	}

	output, err := c.monitor().HumanMonitorCommand(ctx, target.Runtime.QMPPath, "info usernet")
	if err != nil {
		return false, &ControlError{Operation: "inspect port publications", Socket: target.Runtime.QMPPath, Cause: err}
	}
	return usernetHasForward(output, forward), nil
}

func usernetHasForward(output string, forward PortForward) bool {
	wantProtocol := strings.ToUpper(forward.Protocol) + "[HOST_FORWARD]"
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 6 || strings.ToUpper(fields[0]) != wantProtocol {
			continue
		}
		hostPort, hostErr := strconv.Atoi(fields[3])
		guestPort, guestErr := strconv.Atoi(fields[5])
		if hostErr != nil || guestErr != nil || hostPort != forward.HostPort || guestPort != forward.GuestPort {
			continue
		}
		if fields[2] == forward.ListenAddress || fields[2] == "*" && (forward.ListenAddress == "" || forward.ListenAddress == "0.0.0.0") {
			return true
		}
	}
	return false
}
