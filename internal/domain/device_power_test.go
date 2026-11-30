// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package domain

import (
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestDevicePowerOwnershipIsExplicitAndScoped(t *testing.T) {
	for _, layout := range []device.PCIInterface{{}, {Chip: true}, {PowerControl: true}, {Chip: true, PowerControl: true}} {
		d := VirtualDevice{Descriptor: device.Descriptor{Ports: map[string]device.PCIInterface{"chip": layout}}}
		for _, action := range []string{"ensure_on", "power_off", "reset", "observe_state", "boot", "console", "observe", "arbitrary"} {
			want := layout.Chip && layout.PowerControl && action != "console" && action != "observe" && action != "arbitrary"
			if got := d.AllowsOperation(DevicePort{Name: "chip"}, action); got != want {
				t.Fatalf("layout=%+v action=%s got=%v", layout, action, got)
			}
			if d.AllowsOperation(DevicePort{Name: "other"}, action) {
				t.Fatal("power ownership escaped its port")
			}
		}
		if !d.AllowsOperation(DevicePort{Name: "chip", Lifecycle: []string{"console"}}, "console") {
			t.Fatal("explicit console grant was lost")
		}
	}
}

func TestDeviceConsoleOwnershipIsIndependentAndScoped(t *testing.T) {
	for _, layout := range []device.PCIInterface{{}, {Chip: true}, {ConsoleControl: true},
		{Chip: true, ConsoleControl: true}, {Chip: true, PowerControl: true, ConsoleControl: true}} {
		d := VirtualDevice{Descriptor: device.Descriptor{Ports: map[string]device.PCIInterface{"chip": layout}}}
		port := DevicePort{Name: "chip"}
		if got, want := d.AllowsOperation(port, "console"), layout.Chip && layout.ConsoleControl; got != want {
			t.Fatalf("layout=%+v console=%v; want=%v", layout, got, want)
		}
		if d.AllowsOperation(DevicePort{Name: "other"}, "console") {
			t.Fatal("console ownership escaped its port")
		}
		if d.AllowsOperation(port, "reset") != (layout.Chip && layout.PowerControl) {
			t.Fatal("console ownership changed power authority")
		}
	}
}
