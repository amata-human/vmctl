// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/NVIDIA/vmctl/internal/logging"
)

func (c *Live) PlanStart(ctx context.Context, request StartRequest) (Runtime, error) {
	if err := ctx.Err(); err != nil {
		return Runtime{}, err
	}
	request, err := planHardwareForHost(request, c.HostArchitecture)
	if err != nil {
		return Runtime{}, err
	}
	directoryPath, err := c.plannedMachineRuntimePath(request.ID, request.Generation)
	if err != nil {
		return Runtime{}, err
	}
	runtime := plannedRuntime(request, directoryPath)
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	runtime.BootID = strconv.FormatInt(now().UTC().UnixNano(), 36)
	logging.Debug(ctx, "QEMU runtime PID path planned", "machine", request.Name, "machine_id", request.ID, "pid_file", runtime.PIDFile)
	return runtime, nil
}

func (c *Live) DiscoverRuntimes(ctx context.Context, machineID string) (_ []RuntimeDiscovery, returnErr error) {
	directory, directoryPath, err := c.openExistingMachineRuntimeDirectory(machineID, "")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() {
		if closeErr := directory.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, runtimeValidationError(directoryPath, "machine runtime directory cannot be closed", closeErr))
		}
	}()
	type candidate struct {
		generation string
		path       string
	}
	candidates := []candidate{{generation: "legacy", path: directoryPath}}
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return nil, runtimeValidationError(directoryPath, "machine runtime directory cannot be read", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(directoryPath, entry.Name())
		generationDirectory, openErr := openRuntimeDirectoryAt(directory, entry.Name(), path, false)
		if openErr != nil {
			return nil, openErr
		}
		if closeErr := generationDirectory.Close(); closeErr != nil {
			return nil, runtimeValidationError(path, "runtime generation directory cannot be closed", closeErr)
		}
		candidates = append(candidates, candidate{generation: entry.Name(), path: path})
	}
	var discovered []RuntimeDiscovery
	for _, candidate := range candidates {
		runtime := plannedRuntime(StartRequest{ID: machineID, Generation: candidate.generation}, candidate.path)
		identity, alive, inspectErr := c.observeRuntimeProcess(runtime)
		if inspectErr != nil {
			return nil, inspectErr
		}
		runtime.PID = identity.PID
		runtime.ProcessStartTime = identity.StartTime
		runtime.HostBootID = identity.HostBootID
		launchPresent := false
		if !alive {
			launchPresent, inspectErr = FindLaunchProcess(ctx, Target{ID: machineID, Runtime: runtime})
			if inspectErr != nil {
				return nil, inspectErr
			}
		}
		if alive || launchPresent {
			discovered = append(discovered, RuntimeDiscovery{Runtime: runtime, Alive: alive, LaunchPresent: launchPresent})
		}
	}
	return discovered, nil
}

func plannedRuntime(request StartRequest, directoryPath string) Runtime {
	runtime := Runtime{
		QEMU:        request.QEMU,
		Generation:  request.Generation,
		Hardware:    request.Hardware,
		Accelerator: request.Accelerator,
		BootID:      request.BootID,
		PIDFile:     filepath.Join(directoryPath, "qemu.pid"), QMPPath: filepath.Join(directoryPath, "qmp.sock"),
		LogPath: filepath.Join(directoryPath, "qemu.log"), SerialPath: filepath.Join(directoryPath, "serial.log"),
		ConsolePath: filepath.Join(directoryPath, serialSocketName),
	}
	if SupportsNetworkHotplug(request) {
		runtime.NetworkTopologyVersion = NetworkTopologyVersion
	}
	if request.GuestAgent {
		runtime.GuestAgentPath = filepath.Join(directoryPath, "guest-agent.sock")
	}
	if request.TPMStateDir != "" {
		runtime.TPMSocketPath = filepath.Join(directoryPath, tpmSocketName)
		runtime.TPMPIDFile = filepath.Join(directoryPath, tpmPIDName)
	}
	return runtime
}
