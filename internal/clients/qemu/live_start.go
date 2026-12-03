// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	gort "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func (c *Live) Start(ctx context.Context, request StartRequest) (_ Runtime, returnErr error) {
	var planErr error
	request, planErr = planHardwareForHost(request, c.HostArchitecture)
	if planErr != nil {
		return Runtime{}, planErr
	}
	type openedRuntimeDirectory struct {
		directory *os.File
		path      string
	}
	opened, err := action.DoValue(ctx, "create QEMU runtime directory", func() (openedRuntimeDirectory, error) {
		directory, path, openErr := c.openMachineRuntimeDirectory(request.ID, request.Generation)
		return openedRuntimeDirectory{directory: directory, path: path}, openErr
	})
	if err != nil {
		if opened.directory != nil {
			err = errors.Join(err, opened.directory.Close())
		}
		return Runtime{}, err
	}
	directory, directoryPath := opened.directory, opened.path
	defer func() {
		if closeErr := directory.Close(); closeErr != nil && returnErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close QEMU runtime directory: %w", closeErr))
		}
		// Once QEMU has started, a directory-descriptor close failure cannot
		// safely turn Start into a failure: callers would tear down state while
		// the VM is already running.
	}()
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	runtime := plannedRuntime(request, directoryPath)
	if runtime.BootID == "" {
		runtime.BootID = strconv.FormatInt(now().UTC().UnixNano(), 36)
	}
	logging.Debug(ctx, "QEMU runtime start prepared", "machine", request.Name, "machine_id", request.ID, "pid_file", runtime.PIDFile, "boot_id", runtime.BootID)
	process := c.Process
	if process == nil {
		process = osProcess{}
	}
	alive, err := process.Alive(runtime.PIDFile)
	if err != nil {
		return Runtime{}, err
	}
	logging.Debug(ctx, "QEMU PID liveness observed before start", "machine", request.Name, "machine_id", request.ID, "pid_file", runtime.PIDFile, "alive", alive)
	hostArchitecture := c.HostArchitecture
	if hostArchitecture == "" {
		hostArchitecture = gort.GOARCH
	}
	if alive {
		if request.BootOnceVolumeID != "" {
			return Runtime{}, fmt.Errorf("%w: media boot requires a fresh runtime generation", ErrRuntimeAlreadyPresent)
		}
		if err := c.configureOneShotBoot(ctx, request, runtime, hostArchitecture); err != nil {
			return Runtime{}, err
		}
		if err := c.captureProcessIdentity(ctx, &runtime); err != nil {
			return runtime, err
		}
		return runtime, nil
	}
	if err := removeStartArtifacts(ctx, directory, directoryPath, request.GuestAgent); err != nil {
		return Runtime{}, err
	}
	stopTPM, err := c.startTPM(ctx, request, runtime, directory, directoryPath)
	if err != nil {
		return Runtime{}, err
	}
	defer func() {
		// swtpm exits on its own once QEMU disconnects; stop it here only when
		// this launch failed before QEMU could take it over.
		if returnErr == nil {
			return
		}
		if alive, aliveErr := process.Alive(runtime.PIDFile); aliveErr == nil && !alive {
			stopTPM()
		}
	}()
	kvmAvailable := true
	probeKVMForRequest, requireKVM, err := kvmProbeForRequest(request, hostArchitecture)
	if err != nil {
		return Runtime{}, err
	}
	if probeKVMForRequest {
		probe := c.KVMProbe
		if probe == nil {
			probe = probeKVM
		}
		if probeErr := probe(); probeErr != nil {
			if requireKVM {
				return Runtime{}, &AccelerationError{
					Policy: request.Accelerator, Reason: "KVM device could not be opened", Kind: ErrKVMUnavailable, Cause: probeErr,
				}
			}
			warn := c.Warn
			if warn == nil {
				warn = warnKVMFallback
			}
			warn(probeErr)
			kvmAvailable = false
		}
	}
	executable, arguments, err := commandForHostKVM(request, runtime, hostArchitecture, kvmAvailable)
	if err != nil {
		return Runtime{}, err
	}
	if request.QEMU != nil {
		executable = filepath.Join(request.QEMU.Directory, "bin", executable)
	} else {
		executable, err = c.nativeExecutable(executable)
		if err != nil {
			return Runtime{}, err
		}
	}
	if request.AllowEgress {
		output := c.VersionOutput
		if output == nil {
			output = subprocess.Output
		}
		version, err := readVersionWithResolver(ctx, request.Architecture, hostArchitecture, output, func(string) (string, error) { return executable, nil })
		if err != nil {
			return Runtime{}, err
		}
		reconnect, err := streamReconnect(version)
		if err != nil {
			return Runtime{}, err
		}
		for i, arg := range arguments {
			if strings.HasPrefix(arg, "stream,id=egress,") {
				arguments[i] = strings.TrimSuffix(arg, ",reconnect-ms=1000") + "," + reconnect
			}
		}
	}
	if request.AllowEgress {
		if c.Egress == nil {
			return Runtime{}, errors.New("external network manager is unavailable")
		}
		if err := c.Egress.Start(ctx, directoryPath, passtForwards(request.PortForwards)); err != nil {
			return Runtime{}, err
		}
		defer func() {
			if returnErr == nil {
				return
			}
			alive, err := process.Alive(runtime.PIDFile)
			if err != nil {
				returnErr = errors.Join(returnErr, err)
				return
			}
			if alive {
				return
			}
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			returnErr = errors.Join(returnErr, c.Egress.Stop(cleanupCtx, directoryPath))
		}()
	}
	// -daemonize returns after device realization has consumed these files.
	// Remove launch credentials on success and on every failed start path.
	defer func() {
		if cleanupErr := removeDeviceConfigurations(directory, directoryPath, len(request.Devices)); cleanupErr != nil {
			if returnErr != nil {
				returnErr = errors.Join(returnErr, cleanupErr)
			} else {
				log.Printf("vm: warning: %v", cleanupErr)
			}
		}
	}()
	for i := range request.Devices {
		if scope := request.Devices[i].Daemon; scope != nil {
			copy := *scope
			copy.Generation = runtime.Generation
			copy.Socket = filepath.Join(c.RuntimeDir, "daemon.sock")
			request.Devices[i].Daemon = &copy
		}
	}
	files := make([]*os.File, 0, len(request.NICs))
	for _, nic := range request.NICs {
		if nic.File != nil {
			files = append(files, nic.File)
		}
	}
	for i := range request.Devices {
		if f := request.Devices[i].NetworkFile; f != nil {
			request.Devices[i].NetworkFD = 3 + len(files)
			files = append(files, f)
		}
	}
	if err := writeDeviceConfigurations(directory, directoryPath, request.Devices); err != nil {
		return Runtime{}, err
	}
	runner := c.Runner
	if runner == nil {
		runner = execRunner{}
	}
	run := func() error {
		logging.Debug(ctx, "QEMU process launch requested", "machine", request.Name, "machine_id", request.ID, "pid_file", runtime.PIDFile)
		return action.Do(ctx, DescribeOperation(OperationStart), func() error {
			return runner.Run(ctx, executable, files, arguments...)
		})
	}
	runWithFallback := func() error {
		runErr := run()
		if runErr == nil {
			return nil
		}
		alive, observeErr := process.Alive(runtime.PIDFile)
		if observeErr != nil {
			return errors.Join(runErr, observeErr)
		}
		if alive {
			return nil
		}
		if requireKVM {
			readFile := c.ReadFile
			if readFile == nil {
				readFile = os.ReadFile
			}
			unavailable, inspectErr := shouldFallbackFromKVM(runtime.LogPath, readFile)
			if inspectErr != nil {
				return errors.Join(runErr, inspectErr)
			}
			if unavailable {
				return &AccelerationError{
					Policy: request.Accelerator, Reason: "QEMU could not initialize KVM", Kind: ErrKVMUnavailable, Cause: runErr,
				}
			}
			return runErr
		}
		if !probeKVMForRequest || !kvmAvailable {
			return runErr
		}
		readFile := c.ReadFile
		if readFile == nil {
			readFile = os.ReadFile
		}
		fallback, inspectErr := shouldFallbackFromKVM(runtime.LogPath, readFile)
		if inspectErr != nil {
			return errors.Join(runErr, inspectErr)
		}
		if !fallback {
			return runErr
		}
		if cleanupErr := removeStartArtifacts(ctx, directory, directoryPath, request.GuestAgent); cleanupErr != nil {
			return errors.Join(runErr, cleanupErr)
		}
		fallbackExecutable, fallbackArguments, commandErr := commandForHostKVM(request, runtime, hostArchitecture, false)
		if commandErr != nil {
			return commandErr
		}
		warn := c.Warn
		if warn == nil {
			warn = warnKVMFallback
		}
		warn(fmt.Errorf("%w: %w", ErrKVMInitialization, runErr))
		if len(request.Devices) != 0 {
			fallbackExecutable, commandErr = c.nativeExecutable(fallbackExecutable)
			if commandErr != nil {
				return commandErr
			}
		}
		if request.AllowEgress {
			if err := c.Egress.Start(ctx, directoryPath, passtForwards(request.PortForwards)); err != nil {
				return err
			}
		}
		for i, arg := range fallbackArguments {
			if strings.HasPrefix(arg, "stream,id=egress,") {
				for _, previous := range arguments {
					if strings.HasPrefix(previous, "stream,id=egress,") {
						fallbackArguments[i] = previous
						break
					}
				}
			}
		}
		executable, arguments = fallbackExecutable, fallbackArguments
		fallbackErr := run()
		if fallbackErr == nil {
			return nil
		}
		alive, observeErr = process.Alive(runtime.PIDFile)
		if observeErr != nil {
			return errors.Join(fallbackErr, observeErr)
		}
		if alive {
			return nil
		}
		return fallbackErr
	}
	startError := func(cause error) error {
		return &StartError{Executable: executable, LogPath: runtime.LogPath, Missing: errors.Is(cause, exec.ErrNotFound) || errors.Is(cause, os.ErrNotExist), Cause: cause}
	}
	if !request.WaitForCloudInit || runtime.SerialPath == "" {
		if err := runWithFallback(); err != nil {
			return Runtime{}, startError(err)
		}
		if err := c.configureOneShotBoot(ctx, request, runtime, hostArchitecture); err != nil {
			return Runtime{}, startError(err)
		}
		if err := c.captureProcessIdentity(ctx, &runtime); err != nil {
			return runtime, startError(err)
		}
		return runtime, nil
	}
	runErr := make(chan error, 1)
	go func() {
		runErr <- runWithFallback()
	}()
	var runResult <-chan error = runErr
	serialReady, runnerDone := false, false
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if !serialReady {
			stat := c.Stat
			if stat == nil {
				stat = os.Stat
			}
			if _, err := stat(runtime.SerialPath); err == nil {
				serialReady = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return Runtime{}, startError(fmt.Errorf("inspect serial console log: %w", err))
			}
		}
		if serialReady && runnerDone {
			if err := c.captureProcessIdentity(ctx, &runtime); err != nil {
				return runtime, startError(err)
			}
			return runtime, nil
		}
		select {
		case err := <-runResult:
			runResult = nil
			if err != nil {
				return Runtime{}, startError(err)
			}
			if err := c.configureOneShotBoot(ctx, request, runtime, hostArchitecture); err != nil {
				return Runtime{}, startError(err)
			}
			runnerDone = true
		case <-ctx.Done():
			return Runtime{}, startError(ctx.Err())
		case <-ticker.C:
		}
	}
}

func (c *Live) configureOneShotBoot(ctx context.Context, request StartRequest, runtime Runtime, hostArchitecture string) error {
	if request.RestoreExecution != "" {
		monitor, ok := c.monitor().(interface {
			WaitRestore(context.Context, string) error
		})
		if !ok {
			return &ControlError{Operation: "load checkpoint", Socket: runtime.QMPPath, Cause: errors.New("QMP monitor cannot observe incoming migration")}
		}
		if err := monitor.WaitRestore(ctx, runtime.QMPPath); err != nil {
			return &ControlError{Operation: "load checkpoint", Socket: runtime.QMPPath, Cause: err}
		}
	}
	for _, nic := range request.NICs {
		if nic.LinkDown {
			if err := c.setLink(ctx, runtime.QMPPath, nic.linkID(), false); err != nil {
				return err
			}
		}
	}
	if err := c.waitForNativeDevices(ctx, request, runtime); err != nil {
		return err
	}
	if request.ObserveLifecycle {
		if c.ObserveBeforeStart == nil {
			return &ControlError{Operation: "observe machine lifecycle", Socket: runtime.QMPPath, Cause: errors.New("daemon lifecycle observer is unavailable")}
		}
		if err := c.ObserveBeforeStart(ctx, request, runtime); err != nil {
			return err
		}
	}
	if request.LeavePaused {
		if request.BeforeGuestStart != nil {
			return request.BeforeGuestStart(ctx)
		}
		return nil
	}
	if request.BootOnceVolumeID != "" {
		return c.configureOneShotMediaBoot(ctx, request, runtime)
	}
	if len(request.ResetBootOrder) != 0 {
		if err := c.configureDefaultBootOrder(ctx, request, runtime); err != nil {
			return err
		}
		if request.BeforeGuestStart != nil {
			if err := request.BeforeGuestStart(ctx); err != nil {
				return err
			}
		}
		if err := action.Do(ctx, DescribeOperation(OperationResume), func() error { return c.monitor().Execute(ctx, runtime.QMPPath, "cont") }); err != nil {
			return &ControlError{Operation: "resume after restoring default boot order", Socket: runtime.QMPPath, Cause: err}
		}
		return nil
	}
	if request.BootPersistent || !needsOneShotNetworkBootDisarm(request, hostArchitecture) {
		if request.BeforeGuestStart != nil {
			if err := request.BeforeGuestStart(ctx); err != nil {
				return err
			}
		}
		if request.BeforeGuestStart != nil || request.ObserveLifecycle || hasDeferredNativeDevices(request) || hasDisconnectedNIC(request) {
			return c.monitor().Execute(ctx, runtime.QMPPath, "cont")
		}
		return nil
	}
	monitor := c.monitor()
	bootIndexMonitor, ok := monitor.(BootIndexMonitor)
	if !ok {
		return &ControlError{
			Operation: "configure one-shot network boot", Socket: runtime.QMPPath,
			Cause: errors.New("QMP monitor does not support boot-index changes"),
		}
	}
	if err := action.Do(ctx, "configure QEMU one-shot network boot", func() error {
		deviceID, _ := oneShotNetworkBootDevice(request, hostArchitecture)
		return bootIndexMonitor.SetBootIndex(ctx, runtime.QMPPath, deviceID, -1)
	}); err != nil {
		return &ControlError{Operation: "configure one-shot network boot", Socket: runtime.QMPPath, Cause: err}
	}
	if request.BeforeGuestStart != nil {
		if err := request.BeforeGuestStart(ctx); err != nil {
			return err
		}
	}
	if err := action.Do(ctx, DescribeOperation(OperationResume), func() error {
		return monitor.Execute(ctx, runtime.QMPPath, "cont")
	}); err != nil {
		return &ControlError{Operation: "resume after configuring one-shot network boot", Socket: runtime.QMPPath, Cause: err}
	}
	return nil
}

// Poll while guest CPUs are paused. Peer transport and device event callbacks
// remain live, so PCI identity and capacity settle before stock firmware scans.
func (c *Live) waitForNativeDevices(ctx context.Context, request StartRequest, runtime Runtime) error {
	if !hasDeferredNativeDevices(request) {
		return nil
	}
	monitor, ok := c.monitor().(NativeReadinessMonitor)
	if !ok {
		return &ControlError{Operation: "wait for native PCI devices", Socket: runtime.QMPPath, Cause: errors.New("QMP monitor does not support native device readiness")}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for i, d := range request.Devices {
		if !d.Interface.DeferredReady {
			continue
		}
		id := nativeDeviceID(i)
		for {
			ready, err := monitor.NativeReady(ctx, runtime.QMPPath, id)
			if err != nil {
				return &ControlError{Operation: "wait for native PCI device " + id, Socket: runtime.QMPPath, Cause: err}
			}
			if ready {
				break
			}
			select {
			case <-ctx.Done():
				return &ControlError{Operation: "wait for native PCI device " + id, Socket: runtime.QMPPath, Cause: ctx.Err()}
			case <-ticker.C:
			}
		}
	}
	return nil
}

func (c *Live) configureOneShotMediaBoot(ctx context.Context, request StartRequest, runtime Runtime) error {
	deviceID, err := selectedBootVolumeDevice(request)
	if err != nil {
		return err
	}
	monitor := c.monitor()
	bootIndexMonitor, ok := monitor.(BootIndexMonitor)
	if !ok || request.BeforeGuestStart == nil {
		return &ControlError{Operation: "configure one-shot media boot", Socket: runtime.QMPPath,
			Cause: errors.New("media boot requires boot-index support and a durable execution gate")}
	}
	// Firmware has already snapshotted the boot order, so the first boot still
	// connects the companion media. Clearing every media index keeps later resets
	// of this QEMU process from falling through to any inserted medium.
	if err := action.Do(ctx, "configure QEMU one-shot media boot", func() error {
		if request.BootPersistent {
			return nil
		}
		for _, device := range append([]string{deviceID}, companionMediaDevices(request)...) {
			if err := bootIndexMonitor.SetBootIndex(ctx, runtime.QMPPath, device, -1); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return &ControlError{Operation: "configure one-shot media boot", Socket: runtime.QMPPath, Cause: err}
	}
	if err := c.configureDefaultBootOrder(ctx, request, runtime); err != nil {
		return err
	}
	if err := request.BeforeGuestStart(ctx); err != nil {
		return err
	}
	if err := action.Do(ctx, DescribeOperation(OperationResume), func() error {
		return monitor.Execute(ctx, runtime.QMPPath, "cont")
	}); err != nil {
		return &ControlError{Operation: "resume after configuring one-shot media boot", Socket: runtime.QMPPath, Cause: err}
	}
	return nil
}

func (c *Live) captureProcessIdentity(ctx context.Context, runtime *Runtime) error {
	if c.InspectProcess == nil {
		return nil
	}
	identity, alive, err := c.InspectProcess(runtime.PIDFile)
	if err != nil {
		return fmt.Errorf("inspect started QEMU process identity: %w", err)
	}
	if !alive || !identity.Complete() {
		arguments := []any{"pid_file", runtime.PIDFile, "alive", alive, "complete", identity.Complete()}
		arguments = append(arguments, logging.ProcessIdentity("observed", identity.PID, identity.StartTime, identity.HostBootID)...)
		logging.Debug(ctx, "started QEMU process identity is unavailable", arguments...)
		return errors.New("started QEMU process identity is unavailable")
	}
	runtime.PID = identity.PID
	runtime.ProcessStartTime = identity.StartTime
	runtime.HostBootID = identity.HostBootID
	arguments := []any{"pid_file", runtime.PIDFile}
	arguments = append(arguments, logging.ProcessIdentity("observed", identity.PID, identity.StartTime, identity.HostBootID)...)
	logging.Debug(ctx, "started QEMU process identity captured", arguments...)
	return nil
}

func removeStartArtifacts(ctx context.Context, directory *os.File, directoryPath string, guestAgent bool) error {
	artifacts := []struct {
		artifact string
		name     string
	}{{"PID file", "qemu.pid"}, {"QMP socket", "qmp.sock"}, {"lifecycle socket", "lifecycle.sock"}, {"QEMU log", "qemu.log"}, {"serial console log", "serial.log"}, {"serial console socket", serialSocketName}}
	if guestAgent {
		artifacts = append(artifacts, struct {
			artifact string
			name     string
		}{"guest agent socket", "guest-agent.sock"})
	}
	for _, stale := range artifacts {
		if err := action.Do(ctx, "remove stale QEMU "+stale.artifact, func() error {
			return removeRuntimeArtifact(directory, directoryPath, stale.name, stale.artifact)
		}); err != nil {
			return err
		}
		if stale.name == "qemu.pid" {
			logging.Debug(ctx, "stale QEMU PID file removed before start", "pid_file", filepath.Join(directoryPath, stale.name))
		}
	}
	return nil
}

func shouldFallbackFromKVM(logPath string, readFile func(string) ([]byte, error)) (bool, error) {
	data, err := readFile(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inspect QEMU log for KVM fallback: %w", err)
	}
	output := strings.ToLower(string(data))
	for _, marker := range []string{
		"failed to create scratch vcpu with sve enabled",
		"failed to retrieve host cpu features",
	} {
		if strings.Contains(output, marker) {
			return true, nil
		}
	}
	return false, nil
}

func probeKVM() (returnErr error) {
	device, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open /dev/kvm: %w", err)
	}
	defer func() {
		if closeErr := device.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close /dev/kvm: %w", closeErr))
		}
	}()
	return nil
}

func warnKVMFallback(err error) {
	log.Printf("vm: warning: KVM is unavailable; using QEMU software emulation: %v", err)
}

// FinishStart repeats idempotent paused setup for an exact saved process. It
// never creates a process, disk, or network attachment.
func (c *Live) FinishStart(ctx context.Context, request StartRequest, runtime Runtime) error {
	if err := c.validateSavedProcessIdentity(ctx, runtime); err != nil {
		return err
	}
	host := c.HostArchitecture
	if host == "" {
		host = gort.GOARCH
	}
	return c.configureOneShotBoot(ctx, request, runtime, host)
}

// Restore the default only after QEMU has snapshotted the one-time order. The
// current firmware boot sees the override; a guest reset sees the default.
func (c *Live) configureDefaultBootOrder(ctx context.Context, request StartRequest, runtime Runtime) error {
	if len(request.ResetBootOrder) == 0 {
		return nil
	}
	monitor, ok := c.monitor().(BootIndexMonitor)
	if !ok {
		return &ControlError{Operation: "restore default boot order", Socket: runtime.QMPPath, Cause: errors.New("QMP monitor does not support boot-index changes")}
	}
	network, hasNetwork := oneShotNetworkBootDevice(request, request.Architecture)
	devices := map[string]string{domain.BootNetwork: network, domain.BootDisk: "vm-root-device"}
	present := map[string]bool{domain.BootNetwork: hasNetwork, domain.BootDisk: request.DiskPath != ""}
	if err := action.Do(ctx, "restore QEMU default boot order", func() error {
		// Clear both priorities before assigning either to avoid duplicate indexes.
		for _, source := range request.ResetBootOrder {
			if present[source] {
				if err := monitor.SetBootIndex(ctx, runtime.QMPPath, devices[source], -1); err != nil {
					return err
				}
			}
		}
		for index, source := range request.ResetBootOrder {
			if present[source] {
				if err := monitor.SetBootIndex(ctx, runtime.QMPPath, devices[source], index+1); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return &ControlError{Operation: "restore default boot order", Socket: runtime.QMPPath, Cause: err}
	}
	return nil
}
