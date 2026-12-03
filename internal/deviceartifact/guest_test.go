// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact_test

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestDeviceGuestPlatforms(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		architectures, machines []string
		valid                   bool
	}{
		{"x86", []string{"x86_64"}, []string{"q35"}, true},
		{"ARM", []string{"aarch64"}, []string{"virt"}, true},
		{"both", []string{"x86_64", "aarch64"}, []string{"q35", "virt"}, true},
		{"unordered sets", []string{"aarch64", "x86_64"}, []string{"q35", "virt"}, true},
		{"empty", nil, nil, false},
		{"wrong ARM machine", []string{"aarch64"}, []string{"q35"}, false},
		{"wrong x86 machine", []string{"x86_64"}, []string{"virt"}, false},
		{"duplicate ISA", []string{"x86_64", "x86_64"}, []string{"q35", "virt"}, false},
		{"duplicate machine", []string{"x86_64", "aarch64"}, []string{"q35", "q35"}, false},
		{"alias", []string{"arm64"}, []string{"virt"}, false},
		{"extra machine", []string{"aarch64"}, []string{"virt", "q35"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fixture(t).Metadata
			m.GuestArchitectures, m.GuestMachines = tc.architectures, tc.machines
			err := m.Validate()
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || err.Error() != "device package requires x86_64 q35 or aarch64 virt guest platforms without duplicates" {
				t.Fatalf("diagnostic = %v", err)
			}
		})
	}
}

func TestDevicePackageChecksDeclaredGuest(t *testing.T) {
	m := fixture(t).Metadata
	want := "device package is incompatible with this guest\n  guest architecture: aarch64\n  guest machine: virt\n  supported architectures: x86_64\n  supported machines: q35"
	if err := deviceartifact.CheckGuest(m, "aarch64", "virt"); err == nil || err.Error() != want {
		t.Fatalf("diagnostic = %v", err)
	}
	m.GuestArchitectures, m.GuestMachines = []string{"x86_64", "aarch64"}, []string{"q35", "virt"}
	for _, platform := range [][2]string{{"x86_64", "q35"}, {"aarch64", "virt"}, {"x86_64", "pc-q35-11.1"}, {"aarch64", "virt-11.1,gic-version=3"}, {"amd64", "pc-q35-11.1"}, {"arm64", "virt-11.1"}, {"aarch64", ""}} {
		if err := deviceartifact.CheckGuest(m, platform[0], platform[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := deviceartifact.CheckGuest(m, "aarch64", "q35"); err == nil {
		t.Fatal("crossed architecture and machine accepted")
	}
}

func TestI2COnlyGuestPlatforms(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		architectures, machines []string
		valid                   bool
	}{
		{"BMC", []string{"aarch64"}, []string{"ast2600-evb"}, true},
		{"generic ARM", []string{"aarch64"}, []string{"virt"}, false},
		{"x86", []string{"x86_64"}, []string{"q35"}, false},
		{"extra architecture", []string{"aarch64", "x86_64"}, []string{"ast2600-evb"}, false},
		{"extra machine", []string{"aarch64"}, []string{"ast2600-evb", "virt"}, false},
		{"missing platform", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fixture(t).Metadata
			m.Device.Ports = map[string]device.PCIInterface{"target": {I2C: &device.I2CTarget{Bus: 2, Address: 0x50}}}
			m.Runtime.Frontend = deviceartifact.NativeFrontend(m.Device)
			m.GuestArchitectures, m.GuestMachines = tc.architectures, tc.machines
			err := m.Validate()
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			want := "I2C-only device packages require the aarch64 ast2600-evb guest platform"
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v; want %s", err, want)
			}
		})
	}
}
