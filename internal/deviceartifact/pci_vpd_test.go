// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestPCIVPDInterfaceValidation(t *testing.T) {
	for _, size := range []uint32{0, 1, 3, 4, 5, 256, 32768, 32769, ^uint32(0)} {
		p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, PCIVPDBytes: size}
		err := deviceartifact.ValidatePCIInterface(p)
		if size == 0 || (size >= 4 && size <= 32768 && size%4 == 0) {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err == nil || err.Error() != "device PCI VPD requires 4 bytes to 32 KiB in whole dwords" {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}
