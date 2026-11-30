// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"os"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestNativeDeviceOnARM64(t *testing.T) {
	for _, arch := range []string{"arm64", "aarch64", "host", ""} {
		t.Run(arch, func(t *testing.T) {
			r := StartRequest{Architecture: arch, CPUs: 1, MemoryMiB: 512, Devices: []NativeDevice{{Library: "/devices/simple.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 4660, DeviceID: 4592, ClassID: 2176, Revision: 255}, BARs: []uint64{4096}}}}}
			binary, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/arm/qemu.pid"}, "arm64")
			if err != nil {
				t.Fatal(err)
			}
			if binary != "qemu-system-aarch64" {
				t.Fatalf("emulator = %q", binary)
			}
			joined := strings.Join(args, " ")
			for _, want := range []string{"-machine virt", "pcie-root-port,id=vm-pci-bus-1", "bus=pcie.0,addr=0x1.1", "vmctl-pci,id=vm-native-device", "vendor-id=4660,device-id=4592,class-id=2176,revision=255,bar0-size=4096"} {
				if !strings.Contains(joined, want) {
					t.Errorf("missing %q in %s", want, joined)
				}
			}
		})
	}
}

func TestNativeDevicePlatformAndAttachmentLimits(t *testing.T) {
	for _, tc := range []struct {
		isa, machine string
		count        int
		valid        bool
	}{
		{"x86_64", "q35", 1, true},
		{"x86_64", "pc-q35-11.1", 1, true},
		{"aarch64", "virt-11.1,gic-version=3", 1, true},
		{"aarch64", "pc-q35-11.1", 1, false},
		{"x86_64", "virt-11.1", 1, false},
		{"aarch64", "virt", 1, true},
		{"aarch64", "virt,gic-version=3", 1, true},
		{"aarch64", "q35", 1, false},
		{"x86_64", "virt", 1, false},
		{"x86_64", "pc", 1, false},
		{"x86_64", "q35", 2, true},
		{"aarch64", "virt", 2, true},
	} {
		d := NativeDevice{Library: "/devices/simple.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 4660, DeviceID: 4592, ClassID: 2176, Revision: 255}, BARs: []uint64{4096}}}
		devices := []NativeDevice{d}
		if tc.count == 2 {
			devices = append(devices, d)
		}
		_, err := nativeDeviceArguments(StartRequest{Devices: devices}, Runtime{PIDFile: "/run/vm/one/qemu.pid"}, tc.isa, tc.machine)
		if tc.valid {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || err.Error() != "native PCI devices require x86_64 q35 or aarch64 virt guests" {
			t.Fatalf("%+v: diagnostic = %v", tc, err)
		}
	}
}

func TestPlanStartUsesHostArchitectureForPCIReservations(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: directory, HostArchitecture: "arm64"}
	planned, err := client.PlanStart(t.Context(), StartRequest{ID: "node", Architecture: "host", Devices: []NativeDevice{{ID: "native", PCIAddress: "0000:00:1f.0"}}})
	if err != nil {
		t.Fatal(err)
	}
	if planned.Hardware.Platform != "virt" {
		t.Fatalf("platform=%s", planned.Hardware.Platform)
	}
}

func TestNativeDeviceCommandPreservesPinnedMachine(t *testing.T) {
	for _, tc := range []struct{ arch, machine string }{{"x86_64", "pc-q35-11.1"}, {"aarch64", "virt-11.1,gic-version=3"}} {
		t.Run(tc.machine, func(t *testing.T) {
			request := StartRequest{Architecture: tc.arch, MachineType: tc.machine, CPUs: 1, MemoryMiB: 512, Devices: []NativeDevice{{Library: "/devices/simple.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 4660, DeviceID: 4592, ClassID: 2176}, BARs: []uint64{4096}}}}}
			_, args, err := commandForHost(request, Runtime{PIDFile: "/run/vm/test/qemu.pid"}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			for i, arg := range args {
				if arg == "-machine" && i+1 < len(args) && strings.HasPrefix(args[i+1], tc.machine) {
					return
				}
			}
			t.Fatalf("pinned machine missing: %v", args)
		})
	}
}
