// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import "testing"

func TestPCIOptionROMDescriptorLimits(t *testing.T) {
	for _, size := range []uint32{0, 512, 1 << 18, 16 << 20} {
		p := PCIInterface{PCI: PCIIdentity{VendorID: 0x15b3, DeviceID: 0xa2dc, ClassID: 0x0200}, BARs: []uint64{4096}, PCIROMBytes: size}
		if err := ValidatePCIInterface(p); err != nil {
			t.Fatalf("valid size %d: %v", size, err)
		}
	}
	for _, size := range []uint32{1, 511, 513, 1536, 32 << 20} {
		p := PCIInterface{PCI: PCIIdentity{VendorID: 0x15b3, DeviceID: 0xa2dc, ClassID: 0x0200}, BARs: []uint64{4096}, PCIROMBytes: size}
		if err := ValidatePCIInterface(p); err == nil {
			t.Fatalf("accepted size %d", size)
		}
	}
}
