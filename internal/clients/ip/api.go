// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package ip isolates Linux network namespace and iproute2 behavior behind a
// semantic interface. Callers describe links and namespaces; only this package
// constructs ip, nsenter, or unshare command lines.
package ip

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

type Client interface {
	StartNamespace(context.Context, string) (int, error)
	StopNamespace(context.Context, int) error
	ObserveNamespace(int, string) (NamespaceObservation, error)
	EnsureBridge(context.Context, int, Bridge) error
	DeleteBridge(context.Context, int, string) error
	EnsureTap(context.Context, int, Tap) error
	DeleteTap(context.Context, int, string) error
	ObserveTap(context.Context, int, string, string) (TapObservation, error)
	OpenTap(context.Context, int, string) (*os.File, error)
	ObserveExport(context.Context, int, Export) (ExportObservation, error)
	PublishExport(context.Context, int, Export) error
	HideExport(context.Context, string) error
	ObserveHostNetworkLink(context.Context, HostNetworkLink) (HostNetworkLinkObservation, error)
	EnsureHostNetworkLink(context.Context, HostNetworkLink) error
	RemoveHostNetworkLink(context.Context, HostNetworkLink) error
	EnsureWireGuardLink(context.Context, int, WireGuardLink) error
	EnsureVXLAN(context.Context, int, VXLAN) error
	ObserveOverlay(context.Context, int, Overlay) (OverlayObservation, error)
	RemoveOwnedLink(context.Context, int, OwnedLink) error
}

type NamespaceObservation struct {
	Alive            bool
	Owned            bool
	ProcessStartTime uint64
	HostBootID       string
}

type NamespaceError struct {
	Operation Operation
	PID       int
	Cause     error
}

func (e *NamespaceError) Error() string {
	return fmt.Sprintf("%s for network namespace process %d: %v", e.Operation, e.PID, e.Cause)
}

func (e *NamespaceError) Unwrap() error { return e.Cause }

type Bridge struct {
	Name             string
	MTU              int
	GroupForwardMask uint16
}

type Tap struct {
	Name   string
	Bridge string
	MTU    int
}

type TapObservation struct {
	NamespaceAlive bool
	NamespaceOwned bool
	Present        bool
}

type Export struct {
	HostInterface    string
	NetworkInterface string
	HostMAC          string
	Bridge           string
	Alias            string
	MTU              int
}

type ExportState string

const (
	ExportAbsent   ExportState = "absent"
	ExportPresent  ExportState = "present"
	ExportAttached ExportState = "attached"
	ExportPartial  ExportState = "partial"
	ExportConflict ExportState = "conflict"
)

func DescribeOperation(operation Operation) string {
	switch operation {
	case OperationStartNamespace:
		return "start network namespace anchor"
	case OperationStopNamespace:
		return "stop network namespace anchor"
	case OperationEnsureBridge:
		return "configure network bridge"
	case OperationDeleteBridge:
		return "delete network bridge"
	case OperationEnsureTap:
		return "configure TAP interface"
	case OperationDeleteTap:
		return "delete TAP interface"
	case OperationObserveTap:
		return "inspect TAP interface"
	case OperationOpenTap:
		return "open TAP interface"
	case OperationPublishExport:
		return "publish network export"
	case OperationHideExport:
		return "delete network export"
	case OperationObserveHostNetworkLink:
		return "inspect host network link"
	case OperationEnsureHostNetworkLink:
		return "configure host network link"
	case OperationRemoveHostNetworkLink:
		return "remove host network link"
	case OperationEnsureWGLink:
		return "configure WireGuard network link"
	case OperationEnsureVXLAN:
		return "configure VXLAN network link"
	case OperationRemoveLink:
		return "remove owned network link"
	default:
		return "perform network mutation"
	}
}

type ExportObservation struct {
	State             ExportState
	InspectionLimited bool
	Owned             bool
}

type HostNetworkLink struct {
	Bridge            string
	Alias             string
	ExternalInterface string
	ExportInterface   string
	ExportAlias       string
	MTU               int
	GroupForwardMask  uint16
}

type HostNetworkLinkState string

const (
	HostNetworkLinkReady         HostNetworkLinkState = "ready"
	HostNetworkLinkAbsent        HostNetworkLinkState = "absent"
	HostNetworkLinkTargetMissing HostNetworkLinkState = "target-missing"
	HostNetworkLinkPartial       HostNetworkLinkState = "partial"
	HostNetworkLinkConflict      HostNetworkLinkState = "conflict"
)

type HostNetworkLinkObservation struct {
	State             HostNetworkLinkState
	Detail            string
	BridgePresent     bool
	BridgeOwned       bool
	ExternalPresent   bool
	ExternalMaster    string
	ExportPresent     bool
	ExportMaster      string
	UnexpectedMembers []string
}

type HostNetworkLinkError struct {
	Operation string
	Link      string
	Cause     error
}

func (e *HostNetworkLinkError) Error() string {
	return fmt.Sprintf("%s for host network link %q: %v", e.Operation, e.Link, e.Cause)
}

func (e *HostNetworkLinkError) Unwrap() error { return e.Cause }

type HostNetworkLinkConflictError struct {
	Link   string
	Detail string
}

func (e *HostNetworkLinkConflictError) Error() string {
	return fmt.Sprintf("host network link %q conflicts with host state: %s", e.Link, e.Detail)
}

type WireGuardLink struct {
	Name    string
	Alias   string
	Address string
	MTU     int
}

type VXLAN struct {
	Name     string
	Alias    string
	Bridge   string
	Device   string
	LocalIP  string
	RemoteIP string
	VNI      int
	Port     int
	MTU      int
}

type Overlay struct {
	WireGuard WireGuardLink
	VXLAN     VXLAN
}

type OverlayState string

const (
	OverlayReady   OverlayState = "ready"
	OverlayPartial OverlayState = "partial"
)

type OverlayObservation struct {
	State  OverlayState
	Detail string
}

type OwnedLink struct {
	Name  string
	Alias string
}

type Operation string

const (
	OperationStartNamespace         Operation = "ip.start-namespace"
	OperationStopNamespace          Operation = "ip.stop-namespace"
	OperationObserveNamespace       Operation = "ip.observe-namespace"
	OperationEnsureBridge           Operation = "ip.ensure-bridge"
	OperationDeleteBridge           Operation = "ip.delete-bridge"
	OperationEnsureTap              Operation = "ip.ensure-tap"
	OperationDeleteTap              Operation = "ip.delete-tap"
	OperationObserveTap             Operation = "ip.observe-tap"
	OperationOpenTap                Operation = "ip.open-tap"
	OperationObserveExport          Operation = "ip.observe-export"
	OperationPublishExport          Operation = "ip.publish-export"
	OperationHideExport             Operation = "ip.hide-export"
	OperationObserveHostNetworkLink Operation = "ip.observe-host-network-link"
	OperationEnsureHostNetworkLink  Operation = "ip.ensure-host-network-link"
	OperationRemoveHostNetworkLink  Operation = "ip.remove-host-network-link"
	OperationEnsureWGLink           Operation = "ip.ensure-wireguard-link"
	OperationEnsureVXLAN            Operation = "ip.ensure-vxlan"
	OperationObserveOverlay         Operation = "ip.observe-overlay"
	OperationRemoveLink             Operation = "ip.remove-owned-link"
)

const (
	DescribeExportCreateVeth     = "create network export veth"
	DescribeExportEnterNamespace = "enter network export namespace"
	DescribeExportIdentifyHost   = "identify host network export"
	DescribeExportMovePeer       = "move network export peer"
	DescribeExportIdentifyPeer   = "identify network export peer"
	DescribeExportAttachPeer     = "attach network export peer"
	DescribeExportEnableHost     = "enable host network export"
	DescribeExportLeaveNamespace = "leave network export namespace"
	DescribeExportRollback       = "roll back network export veth"
)

var ErrNotInstalled = errors.New("required Linux networking tool is not installed")

type StartError struct {
	Executable string
	Missing    bool
	Policy     bool
	Cause      error
}

func (e *StartError) Error() string {
	return fmt.Sprintf("start network namespace with %s: %v", e.Executable, e.Cause)
}
func (e *StartError) Unwrap() error { return e.Cause }
func (e *StartError) Is(target error) bool {
	return target == ErrNotInstalled && e.Missing || errors.Is(e.Cause, target)
}

type Action struct {
	Sequence  int
	Operation Operation
	PID       int
	Owner     string
	Link      string
	At        time.Time
}
