// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func (c *Live) EnsureBridge(ctx context.Context, pid int, bridge Bridge) error {
	const script = `
if ! ip link show dev "$1" >/dev/null 2>&1; then
    ip link add "$1" type bridge
fi
ip link set dev "$1" type bridge group_fwd_mask "$3"
ip link set dev "$1" mtu "$2" up
`
	if err := c.inNamespace(ctx, pid, "configure network bridge", "sh", "-eu", "-c", script, "sh", bridge.Name, strconv.Itoa(bridge.MTU), strconv.Itoa(int(bridge.GroupForwardMask))); err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network bridge could not be configured",
			Fields: []diagnostic.Field{{Label: "bridge", Value: bridge.Name}}, Cause: err,
		}
	}
	return nil
}

func (c *Live) DeleteBridge(ctx context.Context, pid int, name string) error {
	return c.deleteNamespaceLink(ctx, pid, name, "delete network bridge")
}

func (c *Live) EnsureTap(ctx context.Context, pid int, tap Tap) error {
	const script = `
if ! ip link show dev "$2" >/dev/null 2>&1; then
    ip tuntap add dev "$2" mode tap
fi
ip link set dev "$2" mtu "$3" master "$1" up
`
	return c.inNamespace(ctx, pid, "configure TAP interface", "sh", "-eu", "-c", script, "sh", tap.Bridge, tap.Name, strconv.Itoa(tap.MTU))
}

func (c *Live) DeleteTap(ctx context.Context, pid int, name string) error {
	return c.deleteNamespaceLink(ctx, pid, name, "delete TAP interface")
}

func (c *Live) ObserveTap(ctx context.Context, pid int, owner, name string) (TapObservation, error) {
	namespace, err := c.ObserveNamespace(pid, owner)
	if err != nil {
		return TapObservation{}, err
	}
	observation := TapObservation{NamespaceAlive: namespace.Alive, NamespaceOwned: namespace.Owned}
	if !namespace.Alive || !namespace.Owned {
		return observation, nil
	}
	const script = `
if ! ip link show dev "$1" >/dev/null 2>&1; then
    exit 3
fi
`
	arguments := []string{"--target", strconv.Itoa(pid)}
	if os.Geteuid() != 0 {
		arguments = append(arguments, "--user", "--preserve-credentials")
	}
	arguments = append(arguments, "--net", "--", "sh", "-c", script, "sh", name)
	err = c.commandRunner().Run(ctx, subprocess.Spec{Operation: DescribeOperation(OperationObserveTap), Executable: "nsenter", Arguments: arguments})
	if err == nil {
		observation.Present = true
		return observation, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 {
		return observation, nil
	}
	return TapObservation{}, err
}

func (c *Live) deleteNamespaceLink(ctx context.Context, pid int, name, operation string) error {
	const script = `
if ip link show dev "$1" >/dev/null 2>&1; then
    ip link delete "$1"
fi
`
	return c.inNamespace(ctx, pid, operation, "sh", "-eu", "-c", script, "sh", name)
}

func (c *Live) inNamespace(ctx context.Context, pid int, operation, command string, args ...string) error {
	arguments := []string{"--target", strconv.Itoa(pid)}
	if os.Geteuid() != 0 {
		arguments = append(arguments, "--user", "--preserve-credentials")
	}
	arguments = append(arguments, "--net", "--", command)
	arguments = append(arguments, args...)
	return action.Do(ctx, operation, func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{Operation: operation, Executable: "nsenter", Arguments: arguments})
	})
}
