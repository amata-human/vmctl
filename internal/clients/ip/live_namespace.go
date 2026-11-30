// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type namespaceProcess interface {
	PID() int
	Wait() error
	Kill() error
}

type localNamespaceProcess struct{ command *exec.Cmd }

func (p localNamespaceProcess) PID() int    { return p.command.Process.Pid }
func (p localNamespaceProcess) Wait() error { return p.command.Wait() }
func (p localNamespaceProcess) Kill() error { return p.command.Process.Kill() }

func (c *Live) StartNamespace(ctx context.Context, owner string) (int, error) {
	hostNamespace, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return 0, fmt.Errorf("inspect host network namespace: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("resolve vm executable for network namespace: %w", err)
	}
	arguments := []string{"--user", "--map-root-user", "--net", "--", executable, "_network-anchor", owner}
	credential, _, err := invokingUserCredential()
	if err != nil {
		return 0, &StartError{Executable: "unshare", Cause: err}
	}
	started := false
	var process namespaceProcess
	if err := action.Do(ctx, "start network namespace anchor", func() error {
		command := exec.Command("unshare", arguments...) // #nosec G204 -- executable and arguments are fixed and passed without a shell
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: credential}
		command.Dir, _ = invocation.Directory(ctx)
		if environment, ok := invocation.Environ(ctx); ok {
			command.Env = environment
		}
		startErr := command.Start()
		if startErr == nil {
			process = localNamespaceProcess{command: command}
		}
		started = startErr == nil
		return startErr
	}); err != nil {
		if started {
			stopErr := action.Do(context.WithoutCancel(ctx), "stop unacknowledged network namespace anchor", func() error {
				killErr := process.Kill()
				waitErr := process.Wait()
				var exitErr *exec.ExitError
				if errors.As(waitErr, &exitErr) {
					waitErr = nil
				}
				return errors.Join(killErr, waitErr)
			})
			err = errors.Join(err, stopErr)
		}
		return 0, &StartError{
			Executable: "unshare",
			Missing:    errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist),
			Cause:      err,
		}
	}
	pid := process.PID()
	waitResult := make(chan error, 1)
	go func() { waitResult <- process.Wait() }()
	if err := c.waitForNamespaceReady(ctx, pid, owner, hostNamespace, waitResult); err != nil {
		killErr := action.Do(context.WithoutCancel(ctx), "stop unready network namespace anchor", process.Kill)
		return 0, namespaceStartCleanupError(err, killErr)
	}
	return pid, nil
}

func (c *Live) waitForNamespaceReady(ctx context.Context, pid int, owner, hostNamespace string, waitResult <-chan error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	readlink := c.readlink
	if readlink == nil {
		readlink = os.Readlink
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		alive, aliveErr := c.namespaceProcessAlive(pid)
		if aliveErr != nil {
			return &StartError{Executable: "unshare", Cause: aliveErr}
		}
		if !alive {
			return &StartError{Executable: "unshare", Policy: true, Cause: errors.New("blocked by host security policy")}
		}
		targetNamespace, readErr := readlink(fmt.Sprintf("/proc/%d/ns/net", pid))
		if readErr == nil && targetNamespace != hostNamespace {
			observed, err := c.ObserveNamespace(pid, owner)
			if err != nil {
				return &StartError{Executable: "unshare", Cause: err}
			}
			// unshare changes namespace before exec publishes the anchor's
			// command line. Do not hand off a transient, unowned identity.
			if observed.Alive && observed.Owned && observed.ProcessStartTime > 0 && observed.HostBootID != "" {
				return nil
			}
		} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return &StartError{Executable: "unshare", Cause: readErr}
		}
		select {
		case <-ctx.Done():
			return &StartError{Executable: "unshare", Cause: ctx.Err()}
		case waitErr := <-waitResult:
			if waitErr == nil {
				waitErr = errors.New("network namespace anchor exited before becoming ready")
			}
			return &StartError{Executable: "unshare", Policy: true, Cause: waitErr}
		case <-ticker.C:
		}
	}
}

func namespaceStartCleanupError(startErr, killErr error) error {
	if errors.Is(killErr, syscall.ESRCH) || errors.Is(killErr, os.ErrProcessDone) {
		killErr = nil
	}
	return errors.Join(startErr, killErr)
}

func invokingUserCredential() (*syscall.Credential, bool, error) {
	return parseInvokingUserCredential(os.Geteuid(), os.Getenv("SUDO_UID"), os.Getenv("SUDO_GID"))
}

func parseInvokingUserCredential(effectiveUID int, rawUID, rawGID string) (*syscall.Credential, bool, error) {
	if effectiveUID != 0 {
		return nil, false, nil
	}
	if rawUID == "" && rawGID == "" {
		return nil, false, nil
	}
	uid, uidErr := strconv.ParseUint(rawUID, 10, 32)
	gid, gidErr := strconv.ParseUint(rawGID, 10, 32)
	if uidErr != nil || gidErr != nil || uid == 0 {
		cause := errors.Join(uidErr, gidErr)
		if cause == nil {
			cause = errors.New("sudo identity values are out of range")
		}
		return nil, false, fmt.Errorf("parse SUDO_UID %q and SUDO_GID %q: %w", rawUID, rawGID, cause)
	}
	// ParseUint's 32-bit limit proves both conversions are in range.
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, true, nil // #nosec G115 -- values were parsed with a 32-bit limit
}

func (c *Live) StopNamespace(ctx context.Context, pid int) error {
	if pid < 1 {
		return nil
	}
	var identity runtimeprocess.Identity
	if c.inspectProcess != nil {
		observed, err := c.inspectProcess(pid)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return &NamespaceError{Operation: OperationStopNamespace, PID: pid, Cause: fmt.Errorf("inspect network namespace process identity: %w", err)}
		}
		identity = observed
	}
	err := action.Do(ctx, "stop network namespace anchor", func() error {
		return syscall.Kill(pid, syscall.SIGTERM)
	})
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return &NamespaceError{Operation: OperationStopNamespace, PID: pid, Cause: err}
	}
	if err != nil || !identity.Complete() {
		return nil
	}
	if err := c.waitForNamespaceExit(ctx, identity); err != nil {
		return &NamespaceError{Operation: OperationStopNamespace, PID: pid, Cause: err}
	}
	return nil
}

func (c *Live) waitForNamespaceExit(ctx context.Context, expected runtimeprocess.Identity) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeoutDuration := c.namespaceStopTimeout
	if timeoutDuration <= 0 {
		timeoutDuration = vmdconfig.Default().NetworkNamespaceStopTimeout
	}
	timeout := time.NewTimer(timeoutDuration)
	defer timeout.Stop()
	for {
		observed, err := c.inspectProcess(expected.PID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("wait for network namespace process exit: %w", err)
		}
		if observed.StartTime != expected.StartTime || observed.HostBootID != expected.HostBootID || observed.State == 'Z' || observed.State == 'X' || observed.State == 'x' {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for network namespace process exit: %w", ctx.Err())
		case <-timeout.C:
			return &diagnostic.Error{
				Code: diagnostic.CodeTimeout, Summary: "network namespace process termination timed out",
				Fields: []diagnostic.Field{
					{Label: "process PID", Value: strconv.Itoa(expected.PID)},
					{Label: "configured timeout", Value: timeoutDuration.String()},
				},
				Cause: context.DeadlineExceeded,
			}
		case <-ticker.C:
		}
	}
}

func (c *Live) namespaceProcessAlive(pid int) (bool, error) {
	if c.processAliveByID != nil {
		return c.processAliveByID(pid)
	}
	return processAlive(pid)
}

func (c *Live) ObserveNamespace(pid int, owner string) (NamespaceObservation, error) {
	alive, err := c.namespaceProcessAlive(pid)
	if err != nil {
		return NamespaceObservation{}, fmt.Errorf("inspect network namespace process %d: %w", pid, err)
	}
	observation := NamespaceObservation{Alive: alive, Owned: alive && owner == ""}
	if !alive {
		return observation, nil
	}
	if c.inspectProcess != nil {
		identity, inspectErr := c.inspectProcess(pid)
		if inspectErr != nil {
			if errors.Is(inspectErr, os.ErrNotExist) {
				return NamespaceObservation{}, nil
			}
			return observation, fmt.Errorf("inspect network namespace process identity: %w", inspectErr)
		}
		if identity.State == 'Z' || identity.State == 'X' || identity.State == 'x' {
			return NamespaceObservation{}, nil
		}
		observation.ProcessStartTime = identity.StartTime
		observation.HostBootID = identity.HostBootID
	}
	if owner == "" {
		return observation, nil
	}
	readFile := c.readFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	data, err := readFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NamespaceObservation{}, nil
		}
		return observation, fmt.Errorf("inspect network namespace owner: %w", err)
	}
	observation.Owned = namespaceCommandOwned(data, owner)
	return observation, nil
}

func namespaceCommandOwned(commandLine []byte, owner string) bool {
	arguments := bytes.Split(bytes.TrimSuffix(commandLine, []byte{0}), []byte{0})
	// The unshare launcher also contains these arguments, but has not yet
	// exec'd the anchor. Only the final command establishes ownership.
	return len(arguments) == 3 && string(arguments[1]) == "_network-anchor" && string(arguments[2]) == owner
}

func processAlive(pid int) (bool, error) {
	if pid < 1 {
		return false, nil
	}
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}
