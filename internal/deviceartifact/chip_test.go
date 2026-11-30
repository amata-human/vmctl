// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package deviceartifact_test

import (
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestChipEndpointIsMetadataWithoutPCI(t *testing.T) {
	d := fixture(t).Metadata.Device
	names := d.PortNames()
	d.Ports[names[1]] = device.PCIInterface{Chip: true}
	if err := deviceartifact.ValidateDescriptor(d); err != nil {
		t.Fatal(err)
	}
	if err := deviceartifact.ValidatePCIInterface(d.Ports[names[1]]); err == nil || err.Error() != "chip power port has no PCI frontend" {
		t.Fatal(err)
	}
	for _, p := range []device.PCIInterface{{Chip: true, BARs: []uint64{4096}}, {Chip: true, DMA: true}, {Chip: true, PCI: device.PCIIdentity{VendorID: 1}}, {Chip: true, NoINTx: true}, {Chip: true, DeferredReady: true}} {
		if err := deviceartifact.ValidatePort(p); err == nil || err.Error() != "chip power port cannot declare a PCI interface" {
			t.Fatal(err)
		}
	}
}
