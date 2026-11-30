// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"os"
	"time"
)

type Network struct {
	ID                        string         `json:"id"`
	Name                      string         `json:"name"`
	Bridge                    string         `json:"bridge"`
	MTU                       int            `json:"mtu"`
	Options                   NetworkOptions `json:"options"`
	NamespacePID              int            `json:"namespace_pid,omitempty"`
	NamespaceProcessStartTime uint64         `json:"namespace_process_start_time,omitempty"`
	NamespaceHostBootID       string         `json:"namespace_host_boot_id,omitempty"`
	CreatedAt                 time.Time      `json:"created_at"`
	Stack                     string         `json:"stack,omitempty"`
}

type NetworkOptions struct {
	ForwardLLDP bool `json:"forward-lldp"`
}

type ExportDesiredState string

const (
	ExportVisible ExportDesiredState = "visible"
	ExportHidden  ExportDesiredState = "hidden"
)

type ExportOperationState string

const (
	ExportReady    ExportOperationState = "ready"
	ExportApplying ExportOperationState = "applying"
)

type NetworkExport struct {
	ID               string               `json:"id"`
	NetworkID        string               `json:"network_id"`
	HostInterface    string               `json:"host_interface"`
	NetworkInterface string               `json:"network_interface"`
	HostMAC          string               `json:"host_mac"`
	MTU              int                  `json:"mtu"`
	DesiredState     ExportDesiredState   `json:"desired_state"`
	OperationState   ExportOperationState `json:"operation_state"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
}

type ExportRuntimeState string

const (
	ExportRuntimePresent  ExportRuntimeState = "present"
	ExportRuntimeAttached ExportRuntimeState = "attached"
	ExportRuntimeAbsent   ExportRuntimeState = "absent"
	ExportRuntimePartial  ExportRuntimeState = "partial"
	ExportRuntimeConflict ExportRuntimeState = "conflict"
)

type NetworkLinkDesiredState string

const (
	NetworkLinkPresent NetworkLinkDesiredState = "present"
	NetworkLinkAbsent  NetworkLinkDesiredState = "absent"
)

type NetworkLinkOperationState string

const (
	NetworkLinkReady    NetworkLinkOperationState = "ready"
	NetworkLinkApplying NetworkLinkOperationState = "applying"
)

type NetworkLink struct {
	ID                string                    `json:"id"`
	NetworkID         string                    `json:"network_id"`
	ExternalInterface string                    `json:"external_interface"`
	Bridge            string                    `json:"bridge"`
	MTU               int                       `json:"mtu"`
	OwnerStack        string                    `json:"owner_stack,omitempty"`
	DesiredState      NetworkLinkDesiredState   `json:"desired_state"`
	OperationState    NetworkLinkOperationState `json:"operation_state"`
	CreatedAt         time.Time                 `json:"created_at"`
	UpdatedAt         time.Time                 `json:"updated_at"`
}

type NetworkLinkRuntimeState string

const (
	NetworkLinkRuntimeReady         NetworkLinkRuntimeState = "ready"
	NetworkLinkRuntimeAbsent        NetworkLinkRuntimeState = "absent"
	NetworkLinkRuntimeTargetMissing NetworkLinkRuntimeState = "target-missing"
	NetworkLinkRuntimePartial       NetworkLinkRuntimeState = "partial"
	NetworkLinkRuntimeConflict      NetworkLinkRuntimeState = "conflict"
)

type NetworkAttachment struct {
	NICs         []NICAttachment
	AllowEgress  bool
	NamespacePID int
}

type NICAttachment struct {
	NativeDevice       string
	AttachmentID       string
	Slot               int
	NetworkID          string
	Bridge             string
	Tap                string
	MTU                int
	NamespacePID       int
	NamespaceHolderPID int
	TapFile            *os.File
}
