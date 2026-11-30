// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"slices"

	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// DeviceDescriptor is the SDK's device interface declaration.
type DeviceDescriptor = device.Descriptor

type VirtualDevice struct {
	Parameters     map[string]string `json:"parameters,omitempty"`
	LifecycleEpoch string            `json:"-"`
	Phase          string            `json:"phase"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Stack          string            `json:"stack"`
	Build          string            `json:"build"`
	Image          string            `json:"image,omitempty"`
	ImageDigest    string            `json:"image_digest,omitempty"`
	Library        string            `json:"library"`
	Descriptor     DeviceDescriptor  `json:"descriptor"`
	Ports          []DevicePort      `json:"ports"`
}

type DevicePort struct {
	Lifecycle []string               `json:"lifecycle,omitempty"`
	Name      string                 `json:"name"`
	BindingID string                 `json:"binding_id"`
	PeerID    string                 `json:"peer_id"`
	PeerIDs   []string               `json:"peer_ids,omitempty"`
	Network   string                 `json:"network"`
	Address   string                 `json:"address"`
	Server    bool                   `json:"server"`
	MachineID string                 `json:"machine_id,omitempty"`
	Policy    transport.Config       `json:"-"`
	Peers     []transport.PeerConfig `json:"-"`
	Offer     string                 `json:"-"`
}

type DeviceAttachment struct {
	Parameters map[string]string      `json:"parameters,omitempty"`
	PCIAddress string                 `json:"pci_address,omitempty"`
	Lifecycle  []string               `json:"lifecycle,omitempty"`
	Name       string                 `json:"name"`
	DeviceID   string                 `json:"device_id"`
	Source     string                 `json:"source"`
	Port       string                 `json:"port"`
	Library    string                 `json:"library"`
	Descriptor DeviceDescriptor       `json:"descriptor"`
	Policy     transport.Config       `json:"-"`
	Peers      []transport.PeerConfig `json:"-"`
}

// DeviceImageUpdate stages a verified package or parameter update against an exact
// catalog snapshot. Bindings and the device descriptor must remain unchanged.
type DeviceImageUpdate struct {
	Expected VirtualDevice
	Desired  VirtualDevice
}

// AllowsOperation combines explicit lifecycle grants with power and console
// ownership declared by the installed device package. Both declarations are
// restricted to their chip port and grant no arbitrary machine control.
func (d VirtualDevice) AllowsOperation(port DevicePort, operation string) bool {
	if slices.Contains(port.Lifecycle, operation) {
		return true
	}
	layout := d.Descriptor.Ports[port.Name]
	if !layout.Chip {
		return false
	}
	if operation == "console" {
		return layout.ConsoleControl
	}
	if !layout.PowerControl {
		return false
	}
	switch operation {
	case "ensure_on", "reset", "observe_state", "power_off", "boot":
		return true
	default:
		return false
	}
}
