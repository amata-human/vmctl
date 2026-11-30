// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"strings"
	"testing"
)

func TestNamedVolumeQEMUIdentityDoesNotFollowListPosition(t *testing.T) {
	two, five := 2, 5
	left := Volume{ID: "left", Path: "/left.raw", Serial: "left-serial", AttachmentSlot: &two}
	right := Volume{ID: "right", Path: "/right.raw", Serial: "right-serial", AttachmentSlot: &five}
	for _, volumes := range [][]Volume{{left, right}, {right, left}, {right}} {
		args := strings.Join(volumeArguments(StartRequest{Volumes: volumes}, nil), " ")
		if !strings.Contains(args, "file=/right.raw,if=none,id=vm-volume-named-5,format=raw") || !strings.Contains(args, "id=vm-volume-device-named-5,drive=vm-volume-named-5,serial=right-serial") {
			t.Fatalf("disk identity followed position: %s", args)
		}
	}
	legacy := strings.Join(volumeArguments(StartRequest{Volumes: []Volume{{Path: "/legacy.raw", Serial: "legacy"}}}, nil), " ")
	if !strings.Contains(legacy, "id=vm-volume-device-0,drive=vm-volume-0,serial=legacy") {
		t.Fatalf("legacy identity changed: %s", legacy)
	}
}

func TestNamedDevicePCIPlacementUsesPersistedHardwareIdentity(t *testing.T) {
	devices := multipleNativeDevices(3)
	devices[0].ID, devices[1].ID, devices[2].ID = "z", "m", "a"
	initial, err := PlanHardware(StartRequest{Name: "node", Architecture: "x86_64", Devices: devices[:2]})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := initial.Hardware.Lookup("device:z")
	if err != nil {
		t.Fatal(err)
	}
	for _, ordered := range [][]NativeDevice{{devices[2], devices[1], devices[0]}, {devices[0], devices[2]}, {devices[0]}} {
		request, err := PlanHardware(StartRequest{Name: "node", Architecture: "x86_64", Devices: ordered, Hardware: initial.Hardware})
		if err != nil {
			t.Fatal(err)
		}
		got, err := request.Hardware.Lookup("device:z")
		if err != nil {
			t.Fatal(err)
		}
		if got != saved {
			t.Fatalf("named device moved: saved=%+v got=%+v", saved, got)
		}
		if _, err := nativeDeviceArguments(request, Runtime{PIDFile: "/run/vm/qemu.pid"}, "x86_64", "q35"); err != nil {
			t.Fatal(err)
		}
	}
}
