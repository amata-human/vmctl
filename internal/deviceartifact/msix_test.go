// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestMSIXInterfaceValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		vectors uint32
		noINTx  bool
		bars    int
		valid   bool
	}{
		{"legacy", 0, false, 6, true}, {"polling", 0, true, 6, true},
		{"minimum", 1, true, 1, true}, {"previous maximum", 64, true, 5, true},
		{"above previous maximum", 65, true, 5, true},
		{"mlx5 profile", 228, true, 5, true}, {"maximum", 2048, true, 5, true},
		{"too many", 2049, true, 1, false}, {"INTx conflict", 1, false, 1, false},
		{"BAR5 conflict", 1, true, 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, NoINTx: tc.noINTx, MSIXVectors: tc.vectors}
			for range tc.bars {
				p.BARs = append(p.BARs, 4096)
			}
			err := deviceartifact.ValidatePCIInterface(p)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			const want = "device MSI-X requires 1 to 2048 vectors, no INTx and BAR5 reserved for its table"
			if err == nil || err.Error() != want {
				t.Fatalf("error=%v, want %s", err, want)
			}
		})
	}
}
