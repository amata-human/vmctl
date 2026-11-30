// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package device

import "testing"

func TestBAR64GeometryUsesExplicitReservedUpperSlot(t *testing.T) {
	base := PCIInterface{PCI: PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096, 4096, 512 << 20, 0}, BAR64Mask: 1 << 2, NoINTx: true, MSIXVectors: 228}
	if err := ValidatePCIInterface(base); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*PCIInterface){
		func(p *PCIInterface) { p.BAR64Mask = 1 << 5 },
		func(p *PCIInterface) { p.BARs = []uint64{4096, 4096, 512 << 20} },
		func(p *PCIInterface) { p.BARs = []uint64{4096, 4096, 512 << 20, 4096} },
		func(p *PCIInterface) { p.BAR64Mask = 1<<2 | 1<<3 },
		func(p *PCIInterface) { p.BAR64Mask = 0 },
	} {
		p := base
		change(&p)
		if ValidatePCIInterface(p) == nil {
			t.Fatalf("invalid geometry accepted: %+v", p)
		}
	}
}
