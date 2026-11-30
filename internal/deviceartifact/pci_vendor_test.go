// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestPCIVendorInterfaceValidation(t *testing.T) {
	for _, size := range []uint32{0, 1, 3, 4, 5, 24, 32, 33, 64, ^uint32(0)} {
		p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, PCIVendorBytes: size}
		err := deviceartifact.ValidatePCIInterface(p)
		if size == 0 || (size >= 4 && size <= 32 && size%4 == 0) {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		const want = "device PCI vendor capability requires 4 to 32 bytes in whole dwords"
		if err == nil || err.Error() != want {
			t.Fatalf("size %d: error=%v", size, err)
		}
	}
}
