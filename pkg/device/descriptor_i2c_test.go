// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package device

import "testing"

func TestI2CDescriptorValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		port PCIInterface
		want string
	}{
		{"minimum", PCIInterface{I2C: &I2CTarget{Bus: 0, Address: 8}}, ""},
		{"maximum", PCIInterface{I2C: &I2CTarget{Bus: 15, Address: 0x77}}, ""},
		{"bus", PCIInterface{I2C: &I2CTarget{Bus: 200, Address: 0x50}}, "I2C target bus is invalid\n  bus: 200\n  supported buses: 0–15"},
		{"low address", PCIInterface{I2C: &I2CTarget{Address: 7}}, "I2C target requires a 7-bit address between 0x08 and 0x77"},
		{"high address", PCIInterface{I2C: &I2CTarget{Address: 0x78}}, "I2C target requires a 7-bit address between 0x08 and 0x77"},
		{"PCI", PCIInterface{I2C: &I2CTarget{Address: 0x50}, PCI: PCIIdentity{VendorID: 1}}, "I2C target cannot declare other port features"},
		{"USB", PCIInterface{I2C: &I2CTarget{Address: 0x50}, USBEndpoint: true}, "I2C target cannot declare other port features"},
		{"chip", PCIInterface{I2C: &I2CTarget{Address: 0x50}, Chip: true}, "I2C target cannot declare other port features"},
		{"DMA", PCIInterface{I2C: &I2CTarget{Address: 0x50}, DMA: true}, "I2C target cannot declare other port features"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePort(tc.port)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v; want %s", err, tc.want)
			}
		})
	}
}
