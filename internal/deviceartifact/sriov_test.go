// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestSRIOVInterfaceValidation(t *testing.T) {
	for _, tc := range []struct {
		total, id        uint16
		dma, msix, valid bool
	}{
		{1, 3, true, true, true}, {255, 3, true, true, true}, {0, 3, true, true, false}, {256, 3, true, true, false},
		{1, 0, true, true, false}, {1, 3, false, true, false}, {1, 3, true, false, false},
	} {
		p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, DMA: tc.dma, NoINTx: true, SRIOV: &device.SRIOV{TotalVFs: tc.total, DeviceID: tc.id}}
		if tc.msix {
			p.MSIXVectors = 2
		}
		err := deviceartifact.ValidatePCIInterface(p)
		if tc.valid {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		const want = "device SR-IOV requires 1 to 255 VFs, a VF device ID, DMA and MSI-X"
		if err == nil || err.Error() != want {
			t.Fatalf("case %+v: %v", tc, err)
		}
	}
}
