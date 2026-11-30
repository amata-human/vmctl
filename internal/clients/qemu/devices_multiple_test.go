// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func multipleNativeDevices(count int) []NativeDevice {
	devices := make([]NativeDevice, count)
	for i := range devices {
		devices[i] = NativeDevice{Library: fmt.Sprintf("/devices/%d.so", i), Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 4660, DeviceID: 4592, ClassID: 2176, Revision: 255}, BARs: []uint64{4096}}}
		devices[i].Configuration.Port = fmt.Sprintf("port-%d", i)
	}
	return devices
}

func TestMultipleNativeDevicePlacement(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		t.Run(arch, func(t *testing.T) {
			r := StartRequest{Architecture: arch, CPUs: 1, MemoryMiB: 512, Devices: multipleNativeDevices(2), GuestAgent: true, VsockCID: 10, AllowEgress: true}
			runtime := Runtime{PIDFile: "/run/vm/one/qemu.pid", GuestAgentPath: "/run/vm/one/qga"}
			_, args, err := commandForHost(r, runtime, arch)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(args, " ")
			for _, want := range []string{
				"pcie-root-port,id=vm-pci-bus-1,chassis=1,slot=1,",
				"vmctl-pci,id=vm-native-device,bus=vm-pci-bus-1,addr=0x0.0,library=/devices/0.so,config=/run/vm/one/device-0.json",
				"pcie-root-port,id=vm-pci-bus-2,chassis=2,slot=2,",
				"vmctl-pci,id=vm-native-device-1,bus=vm-pci-bus-2,addr=0x0.0,library=/devices/1.so,config=/run/vm/one/device-1.json",
			} {
				if strings.Count(joined, want) != 1 {
					t.Errorf("expected one %q in %s", want, joined)
				}
			}
			_, again, err := commandForHost(r, runtime, arch)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(args, again) {
				t.Fatal("unchanged configuration has different placement")
			}
		})
	}
}

func TestNativeDevicePlacementAvoidsNICs(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		r := StartRequest{Architecture: arch, Devices: multipleNativeDevices(32), AllowEgress: true, DiskPath: "/root.qcow2", ConfigDrivePath: "/config.raw", VsockCID: 42, GuestAgent: true}
		for i := 0; i < 64; i++ {
			r.NICs = append(r.NICs, NIC{Slot: i, Tap: fmt.Sprintf("tap%d", i)})
		}
		_, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/test/qemu.pid", GuestAgentPath: "/run/qga"}, arch)
		if err != nil {
			t.Fatal(err)
		}
		assertNoPCICollisions(t, args)
	}
}
func assertNoPCICollisions(t *testing.T, args []string) {
	t.Helper()
	seen := map[string]string{}
	for i, arg := range args {
		if i == 0 || args[i-1] != "-device" {
			continue
		}
		bus, addr := "pcie.0", ""
		for _, part := range strings.Split(arg, ",") {
			if v, ok := strings.CutPrefix(part, "bus="); ok {
				bus = v
			}
			if v, ok := strings.CutPrefix(part, "addr="); ok {
				addr = v
			}
		}
		if addr == "" {
			continue
		}
		key := bus + ":" + addr
		if previous, ok := seen[key]; ok {
			t.Fatalf("collision between %s and %s", previous, arg)
		}
		seen[key] = arg
	}
}
