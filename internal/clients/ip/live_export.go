// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func (c *Live) ObserveExport(ctx context.Context, pid int, export Export) (ExportObservation, error) {
	host, hostExists, err := hostLink(export.HostInterface)
	if err != nil {
		return ExportObservation{}, fmt.Errorf("inspect host veth %q: %w", export.HostInterface, err)
	}
	if hostExists && (!strings.EqualFold(host.mac, export.HostMAC) || host.mtu != export.MTU ||
		(host.alias != "" && host.alias != export.Alias)) {
		return ExportObservation{State: ExportConflict}, nil
	}
	hostOwned := hostExists && (host.alias == "" || host.alias == export.Alias)
	networkExists, identityMatches := false, false
	observation, err := c.ObserveNamespace(pid, "")
	if err != nil {
		return ExportObservation{}, err
	}
	if observation.Alive {
		networkExists, identityMatches, err = c.namespaceLinkState(ctx, pid, export.NetworkInterface, export.Alias)
		if err != nil {
			if os.Geteuid() != 0 && isPermissionError(err) {
				if hostExists {
					return ExportObservation{State: ExportPresent, InspectionLimited: true, Owned: hostOwned}, nil
				}
				return ExportObservation{State: ExportAbsent, InspectionLimited: true}, nil
			}
			return ExportObservation{}, fmt.Errorf("inspect VM-side veth %q: %w", export.NetworkInterface, err)
		}
		if networkExists && !identityMatches {
			return ExportObservation{State: ExportConflict}, nil
		}
	}
	switch {
	case hostExists && networkExists:
		return ExportObservation{State: ExportPresent, Owned: hostOwned && identityMatches}, nil
	case !hostExists && networkExists:
		return ExportObservation{State: ExportAttached, Owned: identityMatches}, nil
	case !hostExists && !networkExists:
		return ExportObservation{State: ExportAbsent}, nil
	default:
		return ExportObservation{State: ExportPartial, Owned: hostOwned}, nil
	}
}

type linkState struct {
	mac   string
	mtu   int
	alias string
}

func hostLink(name string) (linkState, bool, error) {
	link, err := net.InterfaceByName(name)
	if err != nil {
		if missingHostLinkError(err) {
			return linkState{}, false, nil
		}
		return linkState{}, false, err
	}
	alias, err := os.ReadFile(filepath.Join("/sys/class/net", name, "ifalias")) // #nosec G304 -- name was accepted by net.InterfaceByName and the path is fixed in sysfs
	if err != nil {
		return linkState{}, false, err
	}
	return linkState{mac: link.HardwareAddr.String(), mtu: link.MTU, alias: strings.TrimSpace(string(alias))}, true, nil
}

func missingHostLinkError(err error) bool {
	return errors.Is(err, syscall.ENODEV) || errors.Is(err, os.ErrNotExist) ||
		strings.Contains(strings.ToLower(err.Error()), "no such network interface")
}

func (c *Live) namespaceLinkState(ctx context.Context, pid int, name, alias string) (bool, bool, error) {
	const script = `
if ! ip link show dev "$1" >/dev/null 2>&1; then
    exit 3
fi
details="$(ip -details link show dev "$1")"
case "$details" in
    *"alias $2"*) exit 0 ;;
    *) exit 4 ;;
esac
`
	arguments := []string{"--target", strconv.Itoa(pid)}
	if os.Geteuid() != 0 {
		arguments = append(arguments, "--user", "--preserve-credentials")
	}
	arguments = append(arguments, "--net", "--", "sh", "-c", script, "sh", name, alias)
	err := c.commandRunner().Run(ctx, subprocess.Spec{Operation: "inspect network export", Executable: "nsenter", Arguments: arguments})
	if err == nil {
		return true, true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 3:
			return false, false, nil
		case 4:
			return true, false, nil
		}
	}
	return false, false, err
}

func (c *Live) PublishExport(ctx context.Context, pid int, export Export) (returnErr error) {
	runner := c.commandRunner()
	rollbackExport := func(ctx context.Context) error {
		return action.Do(ctx, DescribeExportRollback, func() error {
			return runner.Run(ctx, subprocess.Spec{Operation: "rollback network export", Executable: "ip", Arguments: []string{"link", "delete", export.HostInterface}})
		})
	}
	created := false
	err := action.Do(ctx, DescribeExportCreateVeth, func() error {
		runErr := runner.Run(ctx, subprocess.Spec{Operation: "create network export", Executable: "ip", Arguments: []string{
			"link", "add", "name", export.HostInterface, "address", export.HostMAC, "mtu", strconv.Itoa(export.MTU),
			"type", "veth", "peer", "name", export.NetworkInterface,
		}})
		created = runErr == nil
		return runErr
	})
	if err != nil {
		if created {
			if rollbackErr := rollbackExport(context.WithoutCancel(ctx)); rollbackErr != nil {
				return diagnostic.WithRelated(err, fmt.Errorf("rollback network export: %w", rollbackErr))
			}
		}
		return err
	}
	rollback := true
	defer func() {
		if rollback {
			if err := rollbackExport(context.WithoutCancel(ctx)); err != nil {
				returnErr = diagnostic.WithRelated(returnErr, fmt.Errorf("rollback network export: %w", err))
			}
		}
	}()
	enter := c.enter
	if enter == nil {
		enter = enterNamespace
	}
	type namespaceEntry struct {
		pid     int
		cleanup func() error
	}
	entry, err := action.DoValue(ctx, DescribeExportEnterNamespace, func() (namespaceEntry, error) {
		entryPID, cleanup, enterErr := enter(ctx, pid)
		return namespaceEntry{pid: entryPID, cleanup: cleanup}, enterErr
	})
	if err != nil {
		if entry.cleanup != nil {
			cleanup := onceError(entry.cleanup)
			cleanupErr := action.Do(context.WithoutCancel(ctx), DescribeExportLeaveNamespace, cleanup)
			if cleanupErr != nil {
				if retryErr := action.Do(context.WithoutCancel(ctx), DescribeExportLeaveNamespace, cleanup); retryErr != nil && !errors.Is(cleanupErr, retryErr) {
					cleanupErr = errors.Join(cleanupErr, retryErr)
				}
			}
			return errors.Join(err, namespaceEntryCleanupError(cleanupErr))
		}
		return err
	}
	entryPID, cleanup := entry.pid, entry.cleanup
	cleanup = onceError(cleanup)
	cleaned := false
	defer func() {
		if !cleaned {
			cleanupErr := action.Do(context.WithoutCancel(ctx), DescribeExportLeaveNamespace, cleanup)
			if cleanupErr != nil && !errors.Is(returnErr, cleanupErr) {
				returnErr = diagnostic.WithRelated(returnErr, namespaceEntryCleanupError(cleanupErr))
			}
		}
	}()
	commands := []struct {
		action string
		spec   subprocess.Spec
	}{
		{action: DescribeExportIdentifyHost, spec: subprocess.Spec{Operation: "identify host network export", Executable: "ip", Arguments: []string{"link", "set", "dev", export.HostInterface, "alias", export.Alias}}},
		{action: DescribeExportMovePeer, spec: subprocess.Spec{Operation: "move network export peer", Executable: "ip", Arguments: []string{"link", "set", "dev", export.NetworkInterface, "netns", strconv.Itoa(entryPID)}}},
	}
	for _, command := range commands {
		if err := action.Do(ctx, command.action, func() error { return runner.Run(ctx, command.spec) }); err != nil {
			return err
		}
	}
	if err := c.inNamespace(ctx, entryPID, DescribeExportIdentifyPeer, "ip", "link", "set", "dev", export.NetworkInterface, "alias", export.Alias); err != nil {
		return err
	}
	if err := c.inNamespace(ctx, entryPID, DescribeExportAttachPeer, "ip", "link", "set", "dev", export.NetworkInterface, "mtu", strconv.Itoa(export.MTU), "master", export.Bridge, "up"); err != nil {
		return err
	}
	if err := action.Do(ctx, DescribeExportEnableHost, func() error {
		return runner.Run(ctx, subprocess.Spec{Operation: "enable host network export", Executable: "ip", Arguments: []string{"link", "set", "dev", export.HostInterface, "up"}})
	}); err != nil {
		return err
	}
	if err := action.Do(ctx, DescribeExportLeaveNamespace, cleanup); err != nil {
		return namespaceEntryCleanupError(err)
	}
	cleaned = true
	rollback = false
	return nil
}

func onceError(effect func() error) func() error {
	var once sync.Once
	var result error
	return func() error {
		once.Do(func() { result = effect() })
		return result
	}
}

func namespaceEntryCleanupError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("stop temporary namespace entry process: %w", err)
}

func enterNamespace(ctx context.Context, pid int) (int, func() error, error) {
	networkPath := fmt.Sprintf("/proc/%d/ns/net", pid)
	target, err := os.Readlink(networkPath)
	if err != nil {
		return 0, nil, fmt.Errorf("inspect retained network namespace: %w", err)
	}
	command := exec.CommandContext(ctx, "nsenter", namespaceEntryArguments(pid, os.Geteuid())...) // #nosec G204 -- pid and effective UID select fixed nsenter arguments without a shell
	command.Dir, _ = invocation.Directory(ctx)
	if environment, ok := invocation.Environ(ctx); ok {
		command.Env = environment
	}
	if err := command.Start(); err != nil {
		return 0, nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- command.Wait()
	}()
	cleanup := func() error {
		stopErr := command.Process.Signal(syscall.SIGTERM)
		select {
		case waitErr := <-done:
			return namespaceEntryWaitError(stopErr, waitErr)
		case <-time.After(time.Second):
			if errors.Is(stopErr, os.ErrProcessDone) {
				stopErr = nil
			}
			killErr := command.Process.Kill()
			if errors.Is(killErr, os.ErrProcessDone) {
				killErr = nil
			}
			return errors.Join(stopErr, killErr)
		}
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, readErr := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", command.Process.Pid))
		if readErr == nil && current == target {
			return command.Process.Pid, cleanup, nil
		}
		select {
		case <-ctx.Done():
			return 0, nil, errors.Join(ctx.Err(), cleanup())
		case waitErr := <-done:
			if waitErr == nil {
				waitErr = errors.New("process exited without entering the namespace")
			}
			return 0, nil, fmt.Errorf("namespace entry process exited: %w", waitErr)
		case <-ticker.C:
		}
	}
}

func namespaceEntryArguments(pid, effectiveUID int) []string {
	if effectiveUID != 0 {
		return []string{
			"--target", strconv.Itoa(pid), "--user", "--preserve-credentials",
			"--net", "--", "sleep", "infinity",
		}
	}
	return []string{"--net=/proc/" + strconv.Itoa(pid) + "/ns/net", "--", "sleep", "infinity"}
}

func namespaceEntryWaitError(stopErr, waitErr error) error {
	if errors.Is(stopErr, os.ErrProcessDone) {
		// The process exited before cleanup asked it to stop, so its Wait error
		// describes an unexpected failure rather than expected SIGTERM teardown.
		return waitErr
	}
	if stopErr != nil {
		return errors.Join(stopErr, waitErr)
	}
	// A successful SIGTERM normally makes Wait report signal termination; that
	// is an expected cleanup result, not a second failure.
	return nil
}

func (c *Live) HideExport(ctx context.Context, hostInterface string) error {
	return action.Do(ctx, "delete network export", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{Operation: "delete network export", Executable: "ip", Arguments: []string{"link", "delete", hostInterface}})
	})
}
