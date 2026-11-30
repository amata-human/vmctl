// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic, stateful Linux IP implementation
// for application and CLI integration tests. It never changes host networking.
package dryrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
)

type EffectPoint string

const (
	BeforeEffect EffectPoint = "before"
	AfterEffect  EffectPoint = "after"
)

type Fault struct {
	Operation  toolip.Operation
	Occurrence int
	Point      EffectPoint
	Err        error
}

type Namespace struct {
	PID     int
	Owner   string
	Alive   bool
	Bridges map[string]toolip.Bridge
	Taps    map[string]toolip.Tap
	WGLinks map[string]toolip.WireGuardLink
	VXLANS  map[string]toolip.VXLAN
}

type Client struct {
	mu             sync.Mutex
	now            time.Time
	nextPID        int
	actions        []toolip.Action
	namespaces     map[int]Namespace
	exports        map[string]exportState
	hostInterfaces map[string]HostInterface
	hostLinks      map[string]toolip.HostNetworkLink
	faults         []Fault
	calls          map[toolip.Operation]int
}

type HostInterface struct {
	Name   string
	Kind   string
	MTU    int
	Up     bool
	HasL3  bool
	Master string
}

type exportState struct {
	spec          toolip.Export
	namespacePID  int
	hostPresent   bool
	peerPresent   bool
	identityValid bool
}

var _ toolip.Client = (*Client)(nil)

func New() *Client {
	return &Client{
		now:            time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		nextPID:        4242,
		namespaces:     make(map[int]Namespace),
		exports:        make(map[string]exportState),
		hostInterfaces: make(map[string]HostInterface),
		hostLinks:      make(map[string]toolip.HostNetworkLink),
		calls:          make(map[toolip.Operation]int),
	}
}

func (c *Client) AddHostInterface(iface HostInterface) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if iface.Kind == "" {
		iface.Kind = "veth"
	}
	if iface.MTU == 0 {
		iface.MTU = 1500
	}
	c.hostInterfaces[iface.Name] = iface
}

func (c *Client) HostInterfaces() map[string]HostInterface {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneMap(c.hostInterfaces)
}

func (c *Client) SetNextPID(pid int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextPID = pid
}

func (c *Client) AddNamespace(pid int, owner string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.namespaces[pid] = newNamespace(pid, owner)
}

func (c *Client) AddProcess(pid int) { c.AddNamespace(pid, "") }

func (c *Client) AttachExport(hostInterface string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.exports[hostInterface]
	current.hostPresent = false
	current.peerPresent = true
	c.exports[hostInterface] = current
}

func (c *Client) AddFault(fault Fault) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fault.Occurrence < 1 {
		fault.Occurrence = 1
	}
	if fault.Point == "" {
		fault.Point = BeforeEffect
	}
	if fault.Err == nil {
		fault.Err = errors.New("injected IP failure")
	}
	c.faults = append(c.faults, fault)
}

func (c *Client) Actions() []toolip.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]toolip.Action(nil), c.actions...)
}

func (c *Client) Namespaces() map[int]Namespace {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[int]Namespace, len(c.namespaces))
	for pid, namespace := range c.namespaces {
		namespace.Bridges = cloneMap(namespace.Bridges)
		namespace.Taps = cloneMap(namespace.Taps)
		namespace.WGLinks = cloneMap(namespace.WGLinks)
		namespace.VXLANS = cloneMap(namespace.VXLANS)
		result[pid] = namespace
	}
	return result
}

func cloneMap[K comparable, V any](source map[K]V) map[K]V {
	result := make(map[K]V, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func (c *Client) StartNamespace(ctx context.Context, owner string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fault := c.begin(toolip.OperationStartNamespace, 0, owner, "")
	return action.DoValue(ctx, toolip.DescribeOperation(toolip.OperationStartNamespace), func() (int, error) {
		if err := fault.at(BeforeEffect); err != nil {
			return 0, err
		}
		pid := c.nextPID
		for {
			if _, exists := c.namespaces[pid]; !exists {
				break
			}
			pid++
		}
		c.nextPID = pid + 1
		c.namespaces[pid] = newNamespace(pid, owner)
		if err := fault.at(AfterEffect); err != nil {
			return 0, err
		}
		return pid, nil
	})
}

func (c *Client) StopNamespace(ctx context.Context, pid int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	fault := c.begin(toolip.OperationStopNamespace, pid, "", "")
	if err := fault.at(BeforeEffect); err != nil {
		return err
	}
	return action.Do(ctx, "stop network namespace anchor", func() error {
		namespace, ok := c.namespaces[pid]
		if ok {
			namespace.Alive = false
			c.namespaces[pid] = namespace
		}
		return fault.at(AfterEffect)
	})
}

func (c *Client) ObserveNamespace(pid int, owner string) (toolip.NamespaceObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fault := c.begin(toolip.OperationObserveNamespace, pid, owner, "")
	if err := fault.at(BeforeEffect); err != nil {
		return toolip.NamespaceObservation{}, err
	}
	namespace, ok := c.namespaces[pid]
	alive := ok && namespace.Alive
	observation := toolip.NamespaceObservation{
		Alive: alive, Owned: alive && (owner == "" || namespace.Owner == owner),
		ProcessStartTime: uint64(pid), HostBootID: "dry-run-host-boot", // #nosec G115 -- dry-run namespace PIDs are generated as non-negative values
	}
	return observation, fault.at(AfterEffect)
}

func (c *Client) EnsureBridge(ctx context.Context, pid int, bridge toolip.Bridge) error {
	return c.changeLink(ctx, toolip.OperationEnsureBridge, pid, bridge.Name, func(namespace *Namespace) {
		namespace.Bridges[bridge.Name] = bridge
	})
}

func (c *Client) DeleteBridge(ctx context.Context, pid int, name string) error {
	return c.changeLink(ctx, toolip.OperationDeleteBridge, pid, name, func(namespace *Namespace) {
		delete(namespace.Bridges, name)
	})
}

func (c *Client) EnsureTap(ctx context.Context, pid int, tap toolip.Tap) error {
	return c.changeLink(ctx, toolip.OperationEnsureTap, pid, tap.Name, func(namespace *Namespace) {
		namespace.Taps[tap.Name] = tap
	})
}

func (c *Client) DeleteTap(ctx context.Context, pid int, name string) error {
	return c.changeLink(ctx, toolip.OperationDeleteTap, pid, name, func(namespace *Namespace) {
		delete(namespace.Taps, name)
	})
}

func (c *Client) ObserveTap(ctx context.Context, pid int, owner, name string) (toolip.TapObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return toolip.TapObservation{}, err
	}
	fault := c.begin(toolip.OperationObserveTap, pid, owner, name)
	if err := fault.at(BeforeEffect); err != nil {
		return toolip.TapObservation{}, err
	}
	namespace, ok := c.namespaces[pid]
	alive := ok && namespace.Alive
	owned := alive && (owner == "" || namespace.Owner == owner)
	_, present := namespace.Taps[name]
	observation := toolip.TapObservation{NamespaceAlive: alive, NamespaceOwned: owned, Present: owned && present}
	return observation, fault.at(AfterEffect)
}

func (c *Client) changeLink(ctx context.Context, operation toolip.Operation, pid int, link string, effect func(*Namespace)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(operation, pid, "", link)
	return action.Do(ctx, toolip.DescribeOperation(operation), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		namespace, ok := c.namespaces[pid]
		if !ok || !namespace.Alive {
			return fmt.Errorf("network namespace %d is absent", pid)
		}
		effect(&namespace)
		c.namespaces[pid] = namespace
		return fault.at(AfterEffect)
	})
}

func (c *Client) OpenTap(ctx context.Context, pid int, name string) (*os.File, error) {
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	fault := c.begin(toolip.OperationOpenTap, pid, "", name)
	namespace, ok := c.namespaces[pid]
	_, tapExists := namespace.Taps[name]
	c.mu.Unlock()
	return action.DoValue(ctx, toolip.DescribeOperation(toolip.OperationOpenTap), func() (*os.File, error) {
		if err := fault.at(BeforeEffect); err != nil {
			return nil, err
		}
		if !ok || !namespace.Alive || !tapExists {
			return nil, fmt.Errorf("TAP %s is absent from network namespace %d", name, pid)
		}
		if after := fault.at(AfterEffect); after != nil {
			return nil, after
		}
		return os.Open(os.DevNull)
	})
}

func (c *Client) ObserveExport(ctx context.Context, pid int, export toolip.Export) (toolip.ExportObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return toolip.ExportObservation{}, err
	}
	fault := c.begin(toolip.OperationObserveExport, pid, "", export.HostInterface)
	if err := fault.at(BeforeEffect); err != nil {
		return toolip.ExportObservation{}, err
	}
	current, exists := c.exports[export.HostInterface]
	state := toolip.ExportAbsent
	owned := false
	if exists {
		switch {
		case current.spec != export:
			state = toolip.ExportConflict
		case current.hostPresent && current.peerPresent:
			state = toolip.ExportPresent
		case !current.hostPresent && current.peerPresent:
			state = toolip.ExportAttached
		case current.hostPresent && !current.peerPresent:
			state = toolip.ExportPartial
		}
		owned = current.spec == export
	}
	return toolip.ExportObservation{State: state, Owned: owned}, fault.at(AfterEffect)
}

func (c *Client) PublishExport(ctx context.Context, pid int, export toolip.Export) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(toolip.OperationPublishExport, pid, "", export.HostInterface)
	if err := fault.at(BeforeEffect); err != nil {
		return err
	}
	namespace, ok := c.namespaces[pid]
	if !ok || !namespace.Alive {
		return fmt.Errorf("network namespace %d is absent", pid)
	}
	if _, ok := namespace.Bridges[export.Bridge]; !ok {
		return fmt.Errorf("bridge %s is absent from network namespace %d", export.Bridge, pid)
	}
	apply := func(description string, effect func(*exportState)) error {
		return action.Do(ctx, description, func() error {
			current := c.exports[export.HostInterface]
			effect(&current)
			c.exports[export.HostInterface] = current
			return nil
		})
	}
	rollback := func() error {
		return action.Do(context.WithoutCancel(ctx), toolip.DescribeExportRollback, func() error {
			delete(c.exports, export.HostInterface)
			return nil
		})
	}
	created := false
	if err := apply(toolip.DescribeExportCreateVeth, func(current *exportState) {
		*current = exportState{spec: export, namespacePID: pid, hostPresent: true}
		created = true
	}); err != nil {
		if created {
			return errors.Join(err, rollback())
		}
		return err
	}
	steps := []struct {
		id     string
		effect func(*exportState)
	}{
		{id: toolip.DescribeExportEnterNamespace, effect: func(*exportState) {}},
		{id: toolip.DescribeExportIdentifyHost, effect: func(*exportState) {}},
		{id: toolip.DescribeExportMovePeer, effect: func(current *exportState) { current.peerPresent = true }},
		{id: toolip.DescribeExportIdentifyPeer, effect: func(current *exportState) { current.identityValid = true }},
		{id: toolip.DescribeExportAttachPeer, effect: func(*exportState) {}},
		{id: toolip.DescribeExportEnableHost, effect: func(*exportState) {}},
		{id: toolip.DescribeExportLeaveNamespace, effect: func(*exportState) {}},
	}
	for _, step := range steps {
		if err := apply(step.id, step.effect); err != nil {
			if step.id == toolip.DescribeExportLeaveNamespace {
				if retryErr := apply(step.id, step.effect); retryErr != nil && !errors.Is(err, retryErr) {
					err = errors.Join(err, retryErr)
				}
			}
			return errors.Join(err, rollback())
		}
	}
	return fault.at(AfterEffect)
}

func (c *Client) HideExport(ctx context.Context, hostInterface string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current := c.exports[hostInterface]
	fault := c.begin(toolip.OperationHideExport, current.namespacePID, "", hostInterface)
	return action.Do(ctx, toolip.DescribeOperation(toolip.OperationHideExport), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		delete(c.exports, hostInterface)
		return fault.at(AfterEffect)
	})
}

func (c *Client) ObserveHostNetworkLink(ctx context.Context, link toolip.HostNetworkLink) (toolip.HostNetworkLinkObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return toolip.HostNetworkLinkObservation{}, err
	}
	fault := c.begin(toolip.OperationObserveHostNetworkLink, 0, "", link.Bridge)
	if err := fault.at(BeforeEffect); err != nil {
		return toolip.HostNetworkLinkObservation{}, err
	}
	observed := c.observeHostNetworkLinkLocked(link)
	return observed, fault.at(AfterEffect)
}

func (c *Client) observeHostNetworkLinkLocked(link toolip.HostNetworkLink) toolip.HostNetworkLinkObservation {
	observed := toolip.HostNetworkLinkObservation{}
	target, targetExists := c.hostInterfaces[link.ExternalInterface]
	if targetExists {
		observed.ExternalPresent = true
		observed.ExternalMaster = target.Master
	}
	export, exportExists := c.exports[link.ExportInterface]
	exportExists = exportExists && export.hostPresent
	if exportExists {
		observed.ExportPresent = true
	}
	current, bridgeExists := c.hostLinks[link.Bridge]
	currentIdentity := current
	currentIdentity.GroupForwardMask = link.GroupForwardMask
	if bridgeExists {
		observed.BridgePresent = true
		observed.BridgeOwned = current.Alias == link.Alias
		if current.ExportInterface == link.ExportInterface && exportExists {
			observed.ExportMaster = link.Bridge
		}
	}
	switch {
	case !targetExists:
		observed.State, observed.Detail = toolip.HostNetworkLinkTargetMissing, "external interface is absent"
	case target.Kind != "veth" && target.Kind != "physical":
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, "external interface is not an Ethernet endpoint"
	case target.MTU != link.MTU:
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, fmt.Sprintf("external interface MTU is %d; expected %d", target.MTU, link.MTU)
	case !target.Up:
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, "external interface is down"
	case target.HasL3:
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, "external interface has an address or route"
	case target.Master != "" && target.Master != link.Bridge:
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, fmt.Sprintf("external interface is attached to master %s", target.Master)
	case !exportExists:
		observed.State, observed.Detail = toolip.HostNetworkLinkPartial, "network export interface is absent"
	case export.spec.Alias != link.ExportAlias || export.spec.MTU != link.MTU:
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, "network export identity does not match"
	case bridgeExists && currentIdentity != link:
		observed.State, observed.Detail = toolip.HostNetworkLinkConflict, "bridge ownership or configuration does not match"
	case bridgeExists && current.GroupForwardMask != link.GroupForwardMask:
		observed.State, observed.Detail = toolip.HostNetworkLinkPartial, "bridge group forwarding mask differs from the network options"
	case bridgeExists && target.Master == link.Bridge:
		observed.State = toolip.HostNetworkLinkReady
	case !bridgeExists && target.Master == "":
		observed.State = toolip.HostNetworkLinkAbsent
	default:
		observed.State, observed.Detail = toolip.HostNetworkLinkPartial, "owned bridge membership is incomplete"
	}
	return observed
}

func (c *Client) EnsureHostNetworkLink(ctx context.Context, link toolip.HostNetworkLink) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(toolip.OperationEnsureHostNetworkLink, 0, "", link.Bridge)
	return action.Do(ctx, toolip.DescribeOperation(toolip.OperationEnsureHostNetworkLink), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		observed := c.observeHostNetworkLinkLocked(link)
		if observed.State == toolip.HostNetworkLinkTargetMissing || observed.State == toolip.HostNetworkLinkConflict {
			return &toolip.HostNetworkLinkConflictError{Link: link.Bridge, Detail: observed.Detail}
		}
		c.hostLinks[link.Bridge] = link
		target := c.hostInterfaces[link.ExternalInterface]
		target.Master = link.Bridge
		c.hostInterfaces[link.ExternalInterface] = target
		return fault.at(AfterEffect)
	})
}

func (c *Client) RemoveHostNetworkLink(ctx context.Context, link toolip.HostNetworkLink) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(toolip.OperationRemoveHostNetworkLink, 0, "", link.Bridge)
	return action.Do(ctx, toolip.DescribeOperation(toolip.OperationRemoveHostNetworkLink), func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		current, exists := c.hostLinks[link.Bridge]
		if exists && current.Alias != link.Alias {
			return &toolip.HostNetworkLinkConflictError{Link: link.Bridge, Detail: "bridge ownership does not match"}
		}
		if target, ok := c.hostInterfaces[link.ExternalInterface]; ok && target.Master == link.Bridge {
			target.Master = ""
			c.hostInterfaces[link.ExternalInterface] = target
		}
		delete(c.hostLinks, link.Bridge)
		return fault.at(AfterEffect)
	})
}

func (c *Client) EnsureWireGuardLink(ctx context.Context, pid int, link toolip.WireGuardLink) error {
	return c.changeLink(ctx, toolip.OperationEnsureWGLink, pid, link.Name, func(namespace *Namespace) {
		namespace.WGLinks[link.Name] = link
	})
}

func (c *Client) EnsureVXLAN(ctx context.Context, pid int, link toolip.VXLAN) error {
	return c.changeLink(ctx, toolip.OperationEnsureVXLAN, pid, link.Name, func(namespace *Namespace) {
		namespace.VXLANS[link.Name] = link
		namespace.Bridges[link.Bridge] = toolip.Bridge{Name: link.Bridge, MTU: link.MTU}
	})
}

func (c *Client) ObserveOverlay(ctx context.Context, pid int, overlay toolip.Overlay) (toolip.OverlayObservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return toolip.OverlayObservation{}, err
	}
	fault := c.begin(toolip.OperationObserveOverlay, pid, "", overlay.WireGuard.Name)
	if err := fault.at(BeforeEffect); err != nil {
		return toolip.OverlayObservation{}, err
	}
	namespace, ok := c.namespaces[pid]
	state := toolip.OverlayObservation{State: toolip.OverlayPartial, Detail: "wireguard-absent"}
	if ok && namespace.Alive {
		if wireguard, exists := namespace.WGLinks[overlay.WireGuard.Name]; exists {
			switch {
			case wireguard.Alias != overlay.WireGuard.Alias:
				state.Detail = "wireguard-owner-conflict"
			case wireguard.Address != overlay.WireGuard.Address:
				state.Detail = "wireguard-address-mismatch"
			case wireguard.MTU != overlay.WireGuard.MTU:
				state.Detail = "wireguard-mtu-mismatch"
			case namespace.Bridges[overlay.VXLAN.Bridge].MTU != overlay.VXLAN.MTU:
				state.Detail = "bridge-mtu-mismatch"
			case namespace.VXLANS[overlay.VXLAN.Name] != overlay.VXLAN:
				state.Detail = "vxlan-config-mismatch"
			default:
				state = toolip.OverlayObservation{State: toolip.OverlayReady}
			}
		}
	}
	return state, fault.at(AfterEffect)
}

func (c *Client) RemoveOwnedLink(ctx context.Context, pid int, link toolip.OwnedLink) error {
	return c.changeLink(ctx, toolip.OperationRemoveLink, pid, link.Name, func(namespace *Namespace) {
		if current, ok := namespace.WGLinks[link.Name]; ok && current.Alias == link.Alias {
			delete(namespace.WGLinks, link.Name)
		}
		if current, ok := namespace.VXLANS[link.Name]; ok && current.Alias == link.Alias {
			delete(namespace.VXLANS, link.Name)
		}
	})
}

func newNamespace(pid int, owner string) Namespace {
	return Namespace{
		PID: pid, Owner: owner, Alive: true,
		Bridges: make(map[string]toolip.Bridge), Taps: make(map[string]toolip.Tap),
		WGLinks: make(map[string]toolip.WireGuardLink), VXLANS: make(map[string]toolip.VXLAN),
	}
}

type selectedFault struct {
	fault Fault
	found bool
}

func (f selectedFault) at(point EffectPoint) error {
	if f.found && f.fault.Point == point {
		return f.fault.Err
	}
	return nil
}

func (c *Client) begin(operation toolip.Operation, pid int, owner, link string) selectedFault {
	c.calls[operation]++
	c.actions = append(c.actions, toolip.Action{Sequence: len(c.actions) + 1, Operation: operation, PID: pid, Owner: owner, Link: link, At: c.now})
	for _, fault := range c.faults {
		if fault.Operation == operation && fault.Occurrence == c.calls[operation] {
			return selectedFault{fault: fault, found: true}
		}
	}
	return selectedFault{}
}

func SortedPIDs(namespaces map[int]Namespace) []int {
	pids := make([]int, 0, len(namespaces))
	for pid := range namespaces {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	return pids
}
