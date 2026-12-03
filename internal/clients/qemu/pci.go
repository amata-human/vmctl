// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"fmt"
	"runtime"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

func nicIdentity(n NIC) string {
	if n.AttachmentID != "" {
		return "nic:" + n.AttachmentID
	}
	return "nic-slot:" + strconv.Itoa(n.Slot)
}
func nativeIdentity(n NativeDevice, index int) string {
	if n.ID != "" {
		return "device:" + n.ID
	}
	return "device-index:" + strconv.Itoa(index)
}
func volumeIdentity(v Volume, index int) string {
	if v.ID != "" {
		return "volume:" + v.ID
	}
	return "volume-index:" + strconv.Itoa(index)
}

// PlanHardware adapts launch requests to the shared hardware planner. The same
// inventory is used by launch preparation, command emission and dry-run clients.
func PlanHardware(request StartRequest) (StartRequest, error) {
	return planHardwareForHost(request, runtime.GOARCH)
}
func planHardwareForHost(request StartRequest, host string) (StartRequest, error) {
	claims := domain.I2CBindings{}
	for index, d := range request.Devices {
		if target := d.Interface.I2C; target != nil {
			binding := d.ID
			if binding == "" {
				binding = nativeIdentity(d, index)
			}
			if err := claims.Claim(request.BoardType, binding, d.PCIAddress, *target); err != nil {
				if problem, ok := err.(*diagnostic.Error); ok && request.MachineType != "" {
					problem.Fields = append(problem.Fields, diagnostic.Field{Label: "machine type", Value: request.MachineType})
				}
				return StartRequest{}, err
			}
		}
	}

	if request.BoardType == domain.BlueFieldBMCBoard {
		request.Hardware = nil
		request.GuestAgent = false
		return request, nil
	}
	if host == "" {
		host = runtime.GOARCH
	}
	isa, err := architecture.Resolve(request.Architecture, host)
	if err != nil {
		return StartRequest{}, &ArchitectureError{Architecture: request.Architecture, Cause: err}
	}
	var inventory []pciplan.Device
	usbPorts := 0
	for i, d := range request.Devices {
		if d.Interface.UsesUSB(d.Parameters) {
			if usbPorts%pciplan.USBPortsPerController == 0 {
				inventory = append(inventory, pciplan.Device{ID: pciplan.NativeUSBController(usbPorts)})
			}
			usbPorts++
			continue
		}
		vfs := 0
		if d.Interface.SRIOV != nil {
			vfs = int(d.Interface.SRIOV.TotalVFs)
		}
		inventory = append(inventory, pciplan.Device{ID: nativeIdentity(d, i), Requested: d.PCIAddress, VFs: vfs})
	}
	if request.DiskPath != "" {
		inventory = append(inventory, pciplan.Device{ID: "root-disk"})
	}
	if request.ConfigDrivePath != "" {
		inventory = append(inventory, pciplan.Device{ID: "config-drive"})
	}
	for i, v := range request.Volumes {
		inventory = append(inventory, pciplan.Device{ID: volumeIdentity(v, i)})
	}
	for _, n := range request.NICs {
		inventory = append(inventory, pciplan.Device{ID: nicIdentity(n)})
	}
	if request.AllowEgress {
		inventory = append(inventory, pciplan.Device{ID: "egress"})
	}
	if request.VsockCID >= 3 {
		inventory = append(inventory, pciplan.Device{ID: "vsock"})
	}
	if request.GuestAgent {
		inventory = append(inventory, pciplan.Device{ID: "guest-agent"})
	}
	platform := "q35"
	if isa == architecture.AArch64 {
		platform = "virt"
	}
	layout, err := pciplan.PlanForPlatform(request.Name, inventory, request.Hardware, platform)
	if err != nil {
		return StartRequest{}, err
	}
	request.Hardware = layout
	return request, nil
}

func pciArguments(layout *pciplan.Layout) map[string]string {
	result := map[string]string{}
	for _, d := range layout.Devices {
		result[d.ID] = ",bus=" + pciplan.BusName(d.Address.Bus) + ",addr=" + d.Address.QEMU() + ",multifunction=on"
	}
	return result
}
func pciBusArguments(layout *pciplan.Layout) []string {
	var args []string
	// Expanders must exist before their root ports. All upstream addresses are
	// explicit; firmware enumerates the sorted ports within each root complex.
	for _, b := range layout.Buses {
		if b.Expander {
			args = append(args, "-device", fmt.Sprintf("pxb-pcie,id=%s,bus_nr=%d,bus=pcie.0,addr=%s,multifunction=on", pciplan.BusName(b.Number), b.Number, b.Upstream.QEMU()))
		}
	}
	for _, b := range layout.Buses {
		if !b.Expander && !b.Dormant {
			if b.Multislot {
				args = append(args, "-device", fmt.Sprintf("pci-bridge,id=%s,chassis_nr=%d,shpc=off,bus=%s,addr=%s,multifunction=on", pciplan.BusName(b.Number), b.Number, pciplan.BusName(b.Upstream.Bus), b.Upstream.QEMU()))
			} else {
				args = append(args, "-device", fmt.Sprintf("pcie-root-port,id=%s,chassis=%d,slot=%d,bus=%s,addr=%s,multifunction=on", pciplan.BusName(b.Number), b.Number, b.Number, pciplan.BusName(b.Upstream.Bus), b.Upstream.QEMU()))
			}
		}
	}
	return args
}
