// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type hostLinkSnapshot struct {
	IfName   string   `json:"ifname"`
	IfAlias  string   `json:"ifalias"`
	LinkType string   `json:"link_type"`
	MTU      int      `json:"mtu"`
	Master   string   `json:"master"`
	Flags    []string `json:"flags"`
	LinkInfo struct {
		Kind string `json:"info_kind"`
		Data struct {
			GroupForwardMask bridgeForwardMask `json:"group_fwd_mask"`
		} `json:"info_data"`
	} `json:"linkinfo"`
	Addresses []struct {
		Family string `json:"family"`
		Local  string `json:"local"`
		Scope  string `json:"scope"`
	} `json:"addr_info"`
}

// iproute2 renders group_fwd_mask as a hexadecimal JSON string. Accept numeric
// JSON too, keeping the value constrained to the kernel's 16-bit field.
type bridgeForwardMask uint16

func (m *bridgeForwardMask) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return fmt.Errorf("decode bridge group forwarding mask: %w", err)
		}
		mask, err := strconv.ParseUint(value, 0, 16)
		if err != nil {
			return fmt.Errorf("decode bridge group forwarding mask: %w", err)
		}
		*m = bridgeForwardMask(mask)
		return nil
	}
	var mask uint16
	if err := json.Unmarshal(data, &mask); err != nil {
		return fmt.Errorf("decode bridge group forwarding mask: %w", err)
	}
	*m = bridgeForwardMask(mask)
	return nil
}

type hostRouteSnapshot struct {
	Destination string `json:"dst"`
	Device      string `json:"dev"`
}

func (c *Live) ObserveHostNetworkLink(ctx context.Context, link HostNetworkLink) (HostNetworkLinkObservation, error) {
	links, routes, err := c.hostNetworkSnapshot(ctx)
	if err != nil {
		return HostNetworkLinkObservation{}, &HostNetworkLinkError{Operation: "inspect host interfaces", Link: link.Bridge, Cause: err}
	}
	byName := make(map[string]hostLinkSnapshot, len(links))
	for _, current := range links {
		byName[current.IfName] = current
	}
	observation := HostNetworkLinkObservation{}
	target, targetExists := byName[link.ExternalInterface]
	if targetExists {
		observation.ExternalPresent = true
		observation.ExternalMaster = target.Master
	}
	export, exportExists := byName[link.ExportInterface]
	if exportExists {
		observation.ExportPresent = true
		observation.ExportMaster = export.Master
	}
	bridge, bridgeExists := byName[link.Bridge]
	if bridgeExists {
		observation.BridgePresent = true
		observation.BridgeOwned = bridge.IfAlias == link.Alias
	}
	for _, current := range links {
		if current.Master == link.Bridge && current.IfName != link.ExternalInterface && current.IfName != link.ExportInterface {
			observation.UnexpectedMembers = append(observation.UnexpectedMembers, current.IfName)
		}
	}
	sort.Strings(observation.UnexpectedMembers)

	switch {
	case !targetExists:
		observation.State, observation.Detail = HostNetworkLinkTargetMissing, "external interface is absent"
	case target.LinkType != "ether" || target.LinkInfo.Kind == "bridge" || target.LinkInfo.Kind == "bond":
		observation.State, observation.Detail = HostNetworkLinkConflict, "external interface is not an Ethernet endpoint"
	case target.MTU != link.MTU:
		observation.State, observation.Detail = HostNetworkLinkConflict, fmt.Sprintf("external interface MTU is %d; expected %d", target.MTU, link.MTU)
	case !hasLinkFlag(target.Flags, "UP"):
		observation.State, observation.Detail = HostNetworkLinkConflict, "external interface is down"
	case hostLinkHasL3(target, routes):
		observation.State, observation.Detail = HostNetworkLinkConflict, "external interface has an address or route"
	case target.Master != "" && target.Master != link.Bridge:
		observation.State, observation.Detail = HostNetworkLinkConflict, fmt.Sprintf("external interface is attached to master %s", target.Master)
	case !exportExists:
		observation.State, observation.Detail = HostNetworkLinkPartial, "network export interface is absent"
	case export.IfAlias != link.ExportAlias:
		observation.State, observation.Detail = HostNetworkLinkConflict, "network export ownership does not match"
	case export.MTU != link.MTU:
		observation.State, observation.Detail = HostNetworkLinkConflict, fmt.Sprintf("network export MTU is %d; expected %d", export.MTU, link.MTU)
	case export.Master != "" && export.Master != link.Bridge:
		observation.State, observation.Detail = HostNetworkLinkConflict, fmt.Sprintf("network export is attached to master %s", export.Master)
	case bridgeExists && (!observation.BridgeOwned || bridge.LinkInfo.Kind != "bridge" || bridge.MTU != link.MTU):
		observation.State, observation.Detail = HostNetworkLinkConflict, "bridge name is occupied by an incompatible or unowned interface"
	case len(observation.UnexpectedMembers) != 0:
		observation.State, observation.Detail = HostNetworkLinkConflict, "bridge has unexpected members: "+strings.Join(observation.UnexpectedMembers, ", ")
	case bridgeExists && uint16(bridge.LinkInfo.Data.GroupForwardMask) != link.GroupForwardMask:
		observation.State, observation.Detail = HostNetworkLinkPartial, "bridge group forwarding mask differs from the network options"
	case bridgeExists && target.Master == link.Bridge && export.Master == link.Bridge:
		observation.State = HostNetworkLinkReady
	case !bridgeExists && target.Master == "" && export.Master == "":
		observation.State = HostNetworkLinkAbsent
	default:
		observation.State, observation.Detail = HostNetworkLinkPartial, "owned bridge membership is incomplete"
	}
	return observation, nil
}

func (c *Live) EnsureHostNetworkLink(ctx context.Context, link HostNetworkLink) error {
	observed, err := c.ObserveHostNetworkLink(ctx, link)
	if err != nil {
		return err
	}
	if observed.State == HostNetworkLinkReady {
		return nil
	}
	if observed.State == HostNetworkLinkTargetMissing || observed.State == HostNetworkLinkConflict {
		return &HostNetworkLinkConflictError{Link: link.Bridge, Detail: observed.Detail}
	}
	runner := c.commandRunner()
	run := func(description string, arguments ...string) error {
		if err := action.Do(ctx, description, func() error {
			return runner.Run(ctx, subprocess.Spec{Operation: "configure host network link", Executable: "ip", Arguments: arguments})
		}); err != nil {
			return &HostNetworkLinkError{Operation: description, Link: link.Bridge, Cause: err}
		}
		return nil
	}
	if !observed.BridgePresent {
		const description = "create and identify host network link bridge"
		if err := action.Do(ctx, description, func() error {
			if err := runner.Run(ctx, subprocess.Spec{Operation: "create host network link bridge", Executable: "ip", Arguments: []string{"link", "add", "name", link.Bridge, "type", "bridge"}}); err != nil {
				return err
			}
			if err := runner.Run(ctx, subprocess.Spec{Operation: "identify host network link bridge", Executable: "ip", Arguments: []string{"link", "set", "dev", link.Bridge, "alias", link.Alias}}); err != nil {
				rollbackErr := runner.Run(context.WithoutCancel(ctx), subprocess.Spec{Operation: "rollback host network link bridge", Executable: "ip", Arguments: []string{"link", "delete", link.Bridge}})
				if rollbackErr != nil {
					return diagnostic.WithRelated(err, fmt.Errorf("rollback host network link bridge: %w", rollbackErr))
				}
				return err
			}
			return nil
		}); err != nil {
			return &HostNetworkLinkError{Operation: description, Link: link.Bridge, Cause: err}
		}
	}
	if err := run("configure host network link forwarding", "link", "set", "dev", link.Bridge, "type", "bridge", "group_fwd_mask", strconv.Itoa(int(link.GroupForwardMask))); err != nil {
		return err
	}
	if err := run("configure host network link bridge", "link", "set", "dev", link.Bridge, "mtu", strconv.Itoa(link.MTU), "up"); err != nil {
		return err
	}
	if observed.ExportMaster != link.Bridge {
		if err := run("attach network export to host bridge", "link", "set", "dev", link.ExportInterface, "master", link.Bridge); err != nil {
			return err
		}
	}
	if observed.ExternalMaster != link.Bridge {
		if err := run("attach external interface to host bridge", "link", "set", "dev", link.ExternalInterface, "master", link.Bridge); err != nil {
			return err
		}
	}
	return nil
}

func (c *Live) RemoveHostNetworkLink(ctx context.Context, link HostNetworkLink) error {
	observed, err := c.ObserveHostNetworkLink(ctx, link)
	if err != nil {
		return err
	}
	if !observed.BridgePresent {
		return nil
	}
	if !observed.BridgeOwned || len(observed.UnexpectedMembers) != 0 {
		detail := "bridge ownership does not match"
		if len(observed.UnexpectedMembers) != 0 {
			detail = "bridge has unexpected members: " + strings.Join(observed.UnexpectedMembers, ", ")
		}
		return &HostNetworkLinkConflictError{Link: link.Bridge, Detail: detail}
	}
	runner := c.commandRunner()
	run := func(description string, arguments ...string) error {
		if err := action.Do(ctx, description, func() error {
			return runner.Run(ctx, subprocess.Spec{Operation: "remove host network link", Executable: "ip", Arguments: arguments})
		}); err != nil {
			return &HostNetworkLinkError{Operation: description, Link: link.Bridge, Cause: err}
		}
		return nil
	}
	if observed.ExternalPresent && observed.ExternalMaster == link.Bridge {
		if err := run("detach external interface from host bridge", "link", "set", "dev", link.ExternalInterface, "nomaster"); err != nil {
			return err
		}
	}
	if observed.ExportPresent && observed.ExportMaster == link.Bridge {
		if err := run("detach network export from host bridge", "link", "set", "dev", link.ExportInterface, "nomaster"); err != nil {
			return err
		}
	}
	return run("delete host network link bridge", "link", "delete", link.Bridge)
}

func (c *Live) hostNetworkSnapshot(ctx context.Context) ([]hostLinkSnapshot, []hostRouteSnapshot, error) {
	output := func(operation string, arguments ...string) ([]byte, error) {
		return action.DoValue(ctx, operation, func() ([]byte, error) {
			return c.commandRunner().Output(ctx, subprocess.Spec{Operation: operation, Executable: "ip", Arguments: arguments})
		})
	}
	linkData, err := output("inspect host network interfaces", "-json", "-details", "address", "show")
	if err != nil {
		return nil, nil, err
	}
	var links []hostLinkSnapshot
	if len(strings.TrimSpace(string(linkData))) != 0 {
		if err := json.Unmarshal(linkData, &links); err != nil {
			return nil, nil, fmt.Errorf("decode host network interfaces: %w", err)
		}
	}
	var routes []hostRouteSnapshot
	for _, arguments := range [][]string{{"-json", "route", "show", "table", "all"}, {"-json", "-6", "route", "show", "table", "all"}} {
		data, routeErr := output("inspect host network routes", arguments...)
		if routeErr != nil {
			return nil, nil, routeErr
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			continue
		}
		var family []hostRouteSnapshot
		if err := json.Unmarshal(data, &family); err != nil {
			return nil, nil, fmt.Errorf("decode host network routes: %w", err)
		}
		routes = append(routes, family...)
	}
	return links, routes, nil
}

func hasLinkFlag(flags []string, want string) bool {
	for _, flag := range flags {
		if flag == want {
			return true
		}
	}
	return false
}

func hostLinkHasL3(link hostLinkSnapshot, routes []hostRouteSnapshot) bool {
	for _, address := range link.Addresses {
		if address.Family == "inet6" && address.Scope == "link" {
			continue
		}
		return true
	}
	for _, route := range routes {
		if route.Device != link.IfName {
			continue
		}
		destination := strings.ToLower(route.Destination)
		if strings.HasPrefix(destination, "fe80:") || strings.HasPrefix(destination, "ff00:") {
			continue
		}
		return true
	}
	return false
}
