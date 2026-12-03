// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package domain

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestI2CBindingDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, board, pci string
		target           device.I2CTarget
		owner            string
		code             diagnostic.Code
		want             string
	}{
		{"unsupported board", "virt", "", device.I2CTarget{Bus: 2, Address: 0x50}, "", diagnostic.CodeInvalidInput,
			"board cannot attach the requested I2C target\n  binding: inventory\n  board: virt\n  bus: 2\n  address: 0x50\n  required board: bluefield3-bmc"},
		{"default board", "", "", device.I2CTarget{Bus: 2, Address: 0x50}, "", diagnostic.CodeInvalidInput,
			"board cannot attach the requested I2C target\n  binding: inventory\n  board: default (no board profile)\n  bus: 2\n  address: 0x50\n  required board: bluefield3-bmc"},
		{"unavailable bus", BlueFieldBMCBoard, "", device.I2CTarget{Bus: 16, Address: 0x50}, "", diagnostic.CodeInvalidInput,
			"I2C target bus is unavailable\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 16\n  address: 0x50\n  supported buses: 0–15"},
		{"PCI address", BlueFieldBMCBoard, "0000:03:00.0", device.I2CTarget{Bus: 2, Address: 0x50}, "", diagnostic.CodeInvalidInput,
			"I2C attachment cannot have a PCI address\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 2\n  address: 0x50\n  PCI address: 0000:03:00.0\n  hint: omit pci_address from the I2C attachment"},
		{"low address", BlueFieldBMCBoard, "", device.I2CTarget{Bus: 2, Address: 7}, "", diagnostic.CodeInvalidInput,
			"I2C target address is invalid\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 2\n  address: 0x7\n  supported addresses: 0x08–0x77"},
		{"high address", BlueFieldBMCBoard, "", device.I2CTarget{Bus: 2, Address: 0x78}, "", diagnostic.CodeInvalidInput,
			"I2C target address is invalid\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 2\n  address: 0x78\n  supported addresses: 0x08–0x77"},
		{"duplicate", BlueFieldBMCBoard, "", device.I2CTarget{Bus: 2, Address: 0x50}, "first", diagnostic.CodeConflict,
			"I2C target address is already in use\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 2\n  address: 0x50\n  conflicting owner: first"},
		{"onboard EEPROM", BlueFieldBMCBoard, "", device.I2CTarget{Bus: 7, Address: 0x50}, "", diagnostic.CodeConflict,
			"I2C target address is already in use\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 7\n  address: 0x50\n  conflicting owner: onboard device"},
		{"onboard sensor", BlueFieldBMCBoard, "", device.I2CTarget{Bus: 8, Address: 0x4d}, "", diagnostic.CodeConflict,
			"I2C target address is already in use\n  binding: inventory\n  board: bluefield3-bmc\n  bus: 8\n  address: 0x4d\n  conflicting owner: onboard device"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := I2CBindings{}
			if tc.owner != "" {
				claims[tc.target] = tc.owner
			}
			err := claims.Claim(tc.board, "inventory", tc.pci, tc.target)
			var d *diagnostic.Error
			if !errors.As(err, &d) || d.Code != tc.code || err.Error() != tc.want {
				t.Fatalf("error = %v; want %s", err, tc.want)
			}
			if claims[tc.target] != tc.owner {
				t.Fatal("failed claim changed ownership")
			}
		})
	}
}

func TestI2CBindingBoundariesAndIndependentBuses(t *testing.T) {
	claims := I2CBindings{}
	for _, target := range []device.I2CTarget{{Bus: 0, Address: 8}, {Bus: 15, Address: 0x77}, {Bus: 1, Address: 8}} {
		if err := claims.Claim(BlueFieldBMCBoard, "target", "", target); err != nil {
			t.Fatal(err)
		}
		if claims[target] != "target" {
			t.Fatal("claim was not recorded")
		}
	}
}
