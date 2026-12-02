// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package device

import "testing"

func TestUSBDescriptorAndSelector(t *testing.T) {
	usb := PCIInterface{USBEndpoint: true}
	pci := PCIInterface{PCI: PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}}
	dual := pci
	dual.USBEndpoint = true
	dual.USBParameter = "transport_enabled"
	for _, port := range []PCIInterface{usb, pci, dual} {
		if err := ValidatePort(port); err != nil {
			t.Fatal(err)
		}
	}
	for _, port := range []PCIInterface{{USBEndpoint: true, DMA: true}, {USBEndpoint: true, Chip: true}, {USBParameter: "transport_enabled"}, {USBEndpoint: true, USBParameter: "transport_enabled"}} {
		if err := ValidatePort(port); err == nil {
			t.Fatalf("accepted invalid port %+v", port)
		}
	}
	descriptor := Descriptor{Ports: map[string]PCIInterface{"guest": dual}}
	if err := descriptor.ValidateParameters(map[string]string{"transport_enabled": "treu"}); err == nil {
		t.Fatal("accepted invalid transport selector")
	}
}
