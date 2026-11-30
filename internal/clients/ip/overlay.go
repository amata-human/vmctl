// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func (c *Live) EnsureWireGuardLink(ctx context.Context, pid int, link WireGuardLink) error {
	const script = `
set -eu
pid="$1" iface="$2" owner="$3"
if nsenter --target "$pid" --net -- ip link show dev "$iface" >/dev/null 2>&1; then
    details="$(nsenter --target "$pid" --net -- ip -details link show dev "$iface")"
    case "$details" in *"alias $owner"*) ;; *) echo "interface $iface in vm namespace is not owned by $owner" >&2; exit 1;; esac
else
    if ip link show dev "$iface" >/dev/null 2>&1; then
        details="$(ip -details link show dev "$iface")"
        case "$details" in *"alias $owner"*) ;; *) echo "host interface $iface is not owned by $owner" >&2; exit 1;; esac
    else
        ip link add dev "$iface" type wireguard
        ip link set dev "$iface" alias "$owner"
    fi
    ip link set dev "$iface" netns "$pid"
fi
nsenter --target "$pid" --net -- ip -6 address flush dev "$iface" scope global
nsenter --target "$pid" --net -- ip address add "$4" dev "$iface"
nsenter --target "$pid" --net -- ip link set dev "$iface" mtu "$5" up
`
	return action.Do(ctx, "configure WireGuard network link", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "configure WireGuard link", Executable: "sh",
			Arguments: []string{"-eu", "-c", script, "sh", strconv.Itoa(pid), link.Name, link.Alias, link.Address, strconv.Itoa(link.MTU)},
		})
	})
}

func (c *Live) EnsureVXLAN(ctx context.Context, pid int, link VXLAN) error {
	const script = `
set -eu
pid="$1" bridge="$2" vxlan="$3" owner="$4" device="$5"
if nsenter --target "$pid" --net -- ip link show dev "$vxlan" >/dev/null 2>&1; then
    details="$(nsenter --target "$pid" --net -- ip -details link show dev "$vxlan")"
    case "$details" in *"alias $owner"*) ;; *) echo "interface $vxlan in vm namespace is not owned by $owner" >&2; exit 1;; esac
else
    nsenter --target "$pid" --net -- ip link add dev "$vxlan" type vxlan id "$6" local "$7" remote "$8" dstport "$9" dev "$device" nolearning
    nsenter --target "$pid" --net -- ip link set dev "$vxlan" alias "$owner"
fi
if ! nsenter --target "$pid" --net -- ip link show dev "$bridge" >/dev/null 2>&1; then
    nsenter --target "$pid" --net -- ip link add dev "$bridge" type bridge
fi
nsenter --target "$pid" --net -- ip link set dev "$bridge" mtu "${10}" up
nsenter --target "$pid" --net -- ip link set dev "$vxlan" mtu "${10}" master "$bridge" up
`
	return action.Do(ctx, "configure VXLAN network link", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "configure VXLAN link", Executable: "sh",
			Arguments: []string{
				"-eu", "-c", script, "sh", strconv.Itoa(pid), link.Bridge, link.Name, link.Alias, link.Device,
				strconv.Itoa(link.VNI), link.LocalIP, link.RemoteIP, strconv.Itoa(link.Port), strconv.Itoa(link.MTU),
			},
		})
	})
}

func (c *Live) ObserveOverlay(ctx context.Context, pid int, overlay Overlay) (OverlayObservation, error) {
	const script = `
set -eu
iface="$1" pair_owner="$2" address="$3" wg_mtu="$4"
bridge="$5" vxlan="$6" segment_owner="$7" vni="$8"
local_ip="$9" remote_ip="${10}" vxlan_port="${11}" segment_mtu="${12}"
runtime=ready
detail=
if ! ip link show dev "$iface" >/dev/null 2>&1; then
    runtime=partial
    detail=wireguard-absent
elif ! ip -details link show dev "$iface" | grep -F "alias $pair_owner" >/dev/null; then
    runtime=partial
    detail=wireguard-owner-conflict
elif ! ip -6 -o address show dev "$iface" | grep -F " $address " >/dev/null; then
    runtime=partial
    detail=wireguard-address-mismatch
elif ! ip -o link show dev "$iface" | grep -F "mtu $wg_mtu" >/dev/null; then
    runtime=partial
    detail=wireguard-mtu-mismatch
elif ! ip link show dev "$bridge" >/dev/null 2>&1; then
    runtime=partial
    detail=bridge-absent
elif ! ip -o link show dev "$bridge" | grep -F "mtu $segment_mtu" >/dev/null; then
    runtime=partial
    detail=bridge-mtu-mismatch
elif ! ip link show dev "$vxlan" >/dev/null 2>&1; then
    runtime=partial
    detail=vxlan-absent
elif ! ip -details link show dev "$vxlan" | grep -F "alias $segment_owner" >/dev/null; then
    runtime=partial
    detail=vxlan-owner-conflict
elif ! ip -details -o link show dev "$vxlan" | grep -F "vxlan id $vni" >/dev/null ||
     ! ip -details -o link show dev "$vxlan" | grep -F "local $local_ip" >/dev/null ||
     ! ip -details -o link show dev "$vxlan" | grep -F "remote $remote_ip" >/dev/null ||
     ! ip -details -o link show dev "$vxlan" | grep -F "dstport $vxlan_port" >/dev/null; then
    runtime=partial
    detail=vxlan-config-mismatch
elif ! ip -o link show dev "$vxlan" | grep -F "mtu $segment_mtu" >/dev/null; then
    runtime=partial
    detail=vxlan-mtu-mismatch
elif ! ip -o link show dev "$vxlan" | grep -F "master $bridge" >/dev/null; then
    runtime=partial
    detail=vxlan-detached
fi
printf '%s\t%s\n' "$runtime" "$detail"
`
	data, err := c.outputNamespace(ctx, pid, "inspect overlay links", "sh", "-c", script, "sh",
		overlay.WireGuard.Name, overlay.WireGuard.Alias, overlay.WireGuard.Address, strconv.Itoa(overlay.WireGuard.MTU),
		overlay.VXLAN.Bridge, overlay.VXLAN.Name, overlay.VXLAN.Alias, strconv.Itoa(overlay.VXLAN.VNI),
		overlay.VXLAN.LocalIP, overlay.VXLAN.RemoteIP, strconv.Itoa(overlay.VXLAN.Port), strconv.Itoa(overlay.VXLAN.MTU))
	if err != nil {
		return OverlayObservation{}, err
	}
	fields := strings.Split(strings.TrimSpace(string(data)), "\t")
	if len(fields) == 1 && fields[0] == string(OverlayReady) {
		fields = append(fields, "")
	}
	if len(fields) != 2 {
		return OverlayObservation{}, fmt.Errorf("IP overlay returned an invalid observation")
	}
	state := OverlayState(fields[0])
	if state != OverlayReady && state != OverlayPartial {
		return OverlayObservation{}, fmt.Errorf("IP overlay returned invalid state %q", fields[0])
	}
	return OverlayObservation{State: state, Detail: fields[1]}, nil
}

func (c *Live) outputNamespace(ctx context.Context, pid int, operation, command string, args ...string) ([]byte, error) {
	arguments := []string{"--target", strconv.Itoa(pid)}
	if os.Geteuid() != 0 {
		arguments = append(arguments, "--user", "--preserve-credentials")
	}
	arguments = append(arguments, "--net", "--", command)
	arguments = append(arguments, args...)
	return c.commandRunner().Output(ctx, subprocess.Spec{Operation: operation, Executable: "nsenter", Arguments: arguments})
}

func (c *Live) RemoveOwnedLink(ctx context.Context, pid int, link OwnedLink) error {
	const script = `
set -eu
pid="$1" iface="$2" owner="$3"
if [ "$pid" -gt 0 ] && [ -e "/proc/$pid/ns/net" ] && nsenter --target "$pid" --net -- ip link show dev "$iface" >/dev/null 2>&1; then
    details="$(nsenter --target "$pid" --net -- ip -details link show dev "$iface")"
    case "$details" in *"alias $owner"*) ;; *) echo "refuse to remove foreign interface $iface" >&2; exit 1;; esac
    nsenter --target "$pid" --net -- ip link delete "$iface"
elif ip link show dev "$iface" >/dev/null 2>&1; then
    details="$(ip -details link show dev "$iface")"
    case "$details" in *"alias $owner"*) ;; *) echo "refuse to remove foreign host interface $iface" >&2; exit 1;; esac
    ip link delete "$iface"
fi
`
	return action.Do(ctx, "remove owned network link", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "remove owned network link", Executable: "sh",
			Arguments: []string{"-eu", "-c", script, "sh", strconv.Itoa(pid), link.Name, link.Alias},
		})
	})
}
