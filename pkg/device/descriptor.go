// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// Descriptor is the interface a device's registered setup declares for each
// port. native.WriteDescriptor produces it; vmctl records it in the package.
type Descriptor struct {
	Filesystem bool                    `json:"filesystem,omitempty"`
	ABI        int                     `json:"abi"`
	Name       string                  `json:"name"`
	Ports      map[string]PCIInterface `json:"ports"`
}

// PortNames returns a stable order for provisioning and diagnostics.
func (d Descriptor) PortNames() []string { return slices.Sorted(maps.Keys(d.Ports)) }

var localName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// ValidName reports whether name is a valid device or port name.
func ValidName(name string) bool { return localName.MatchString(name) }

func invalid(summary string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary}
}

// ValidateDescriptor checks an ABI 2 descriptor with at least one valid port.
func ValidateDescriptor(d Descriptor) error {
	if d.ABI != 2 || !ValidName(d.Name) || len(d.Ports) < 1 {
		return invalid("device manifest requires ABI 2 and at least one named port")
	}
	for _, port := range d.PortNames() {
		if !ValidName(port) {
			return invalid("device manifest requires ABI 2 and at least one named port")
		}
		if err := ValidatePort(d.Ports[port]); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device port interface is invalid", Fields: []diagnostic.Field{{Label: "port", Value: port}}, Cause: err}
		}
	}
	return nil
}

// HasI2CTarget reports whether the library needs the QEMU I2C frontend.
func (d Descriptor) HasI2CTarget() bool {
	for _, port := range d.Ports {
		if port.I2C != nil {
			return true
		}
	}
	return false
}

// OnlyI2CTargets reports whether this package exclusively targets I2C boards.
func (d Descriptor) OnlyI2CTargets() bool {
	for _, port := range d.Ports {
		if port.I2C == nil {
			return false
		}
	}
	return len(d.Ports) > 0
}

// HasUSBEndpoint reports whether any port supports the native USB endpoint ABI.
func (d Descriptor) HasUSBEndpoint() bool {
	for _, port := range d.Ports {
		if port.USBEndpoint {
			return true
		}
	}
	return false
}

// UsesUSB selects a declared transport for a particular device instance.
func (p PCIInterface) UsesUSB(parameters map[string]string) bool {
	return p.USBEndpoint && (p.USBParameter == "" || parameters[p.USBParameter] == "true")
}

// ValidateParameters rejects an ambiguous transport choice before creating an instance.
func (d Descriptor) ValidateParameters(parameters map[string]string) error {
	for _, name := range d.PortNames() {
		key := d.Ports[name].USBParameter
		if value, set := parameters[key]; key != "" && set && value != "true" && value != "false" {
			return invalid("device parameter " + key + " for port " + name + " must be true or false")
		}
	}
	return nil
}

// ValidatePort checks PCI, USB, I2C, and daemon-owned chip declarations.
func ValidatePort(p PCIInterface) error {
	if target := p.I2C; target != nil {
		if target.Bus > 15 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "I2C target bus is invalid", Fields: []diagnostic.Field{{Label: "bus", Value: strconv.Itoa(int(target.Bus))}, {Label: "supported buses", Value: "0–15"}}}
		}
		if target.Address < 0x08 || target.Address > 0x77 {
			return invalid("I2C target requires a 7-bit address between 0x08 and 0x77")
		}
		p.I2C = nil
		if !reflect.DeepEqual(p, PCIInterface{}) {
			return invalid("I2C target cannot declare other port features")
		}
		return nil
	}
	if p.USBParameter != "" && (!p.USBEndpoint || !ValidName(p.USBParameter)) {
		return invalid("invalid USB transport selector")
	}
	if p.USBEndpoint && p.USBParameter == "" {
		p.USBEndpoint = false
		if !reflect.DeepEqual(p, PCIInterface{}) {
			return invalid("USB-only port cannot declare PCI or chip features")
		}
		return nil
	}
	if !p.Chip {
		if p.PowerControl {
			return invalid("device power control requires a chip port")
		}
		if p.ConsoleControl {
			return invalid("device console control requires a chip port")
		}
		return ValidatePCIInterface(p)
	}
	if p.USBEndpoint || p.Checkpoint || p.Network || p.PCI != (PCIIdentity{}) || len(p.BARs) != 0 || p.BAR64Mask != 0 || p.DMA || p.NoINTx || p.MSIXVectors != 0 || p.DeferredReady || p.SRIOV != nil || p.PCIVendorBytes != 0 || p.PCIVPDBytes != 0 || p.PCIROMBytes != 0 {
		return invalid("chip power port cannot declare a PCI interface")
	}
	return nil
}

// ValidatePCIInterface checks a PCI function's identity, BARs and capabilities.
func ValidatePCIInterface(p PCIInterface) error {
	if p.Chip || p.PowerControl || p.ConsoleControl {
		return invalid("chip power port has no PCI frontend")
	}
	if p.PCI.VendorID == 0 || p.PCI.DeviceID == 0 || len(p.BARs) == 0 || len(p.BARs) > 6 {
		return invalid("device PCI interface requires nonzero vendor/device IDs and one to six memory BARs")
	}
	if p.MSIXVectors > 2048 || (p.MSIXVectors != 0 && (!p.NoINTx || len(p.BARs) > 5)) {
		return invalid("device MSI-X requires 1 to 2048 vectors, no INTx and BAR5 reserved for its table")
	}
	if n := p.PCIVendorBytes; n != 0 && (n < 4 || n > 32 || n%4 != 0) {
		return invalid("device PCI vendor capability requires 4 to 32 bytes in whole dwords")
	}
	if n := p.PCIVPDBytes; n != 0 && (n < 4 || n > 32768 || n%4 != 0) {
		return invalid("device PCI VPD requires 4 bytes to 32 KiB in whole dwords")
	}
	if n := p.PCIROMBytes; n != 0 && (n < 512 || n > 16<<20 || n&(n-1) != 0) {
		return invalid("device PCI option ROM size must be a power of two from 512 bytes to 16 MiB")
	}
	if v := p.SRIOV; v != nil && (v.TotalVFs == 0 || v.TotalVFs > 255 || v.DeviceID == 0 || !p.DMA || p.MSIXVectors == 0) {
		return invalid("device SR-IOV requires 1 to 255 VFs, a VF device ID, DMA and MSI-X")
	}
	if p.BAR64Mask & ^uint8(0x1f) != 0 {
		return invalid("device 64-bit BAR mask must select lower slots BAR0 through BAR4")
	}
	for index := 0; index < 6; index++ {
		if p.BAR64Mask&(1<<index) == 0 {
			continue
		}
		if index+1 >= len(p.BARs) || p.BARs[index] == 0 || p.BARs[index+1] != 0 || p.BAR64Mask&(1<<(index+1)) != 0 {
			return invalid("device 64-bit BAR requires one nonzero lower slot and a reserved zero upper slot")
		}
	}
	for index, size := range p.BARs {
		if index > 0 && p.BAR64Mask&(1<<(index-1)) != 0 {
			continue
		}
		if size < 4096 || size > 1<<30 || size&(size-1) != 0 {
			return invalid("device memory BAR size must be a power of two from 4 KiB to 1 GiB")
		}
	}
	return nil
}
