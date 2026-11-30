// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestZeroNICCommandDisablesImplicitNetworking(t *testing.T) {
	for _, arch := range []string{"aarch64", "x86_64"} {
		for _, native := range []bool{false, true} {
			r := StartRequest{Architecture: arch, CPUs: 1, MemoryMiB: 512}
			if native {
				r.Devices = []NativeDevice{{Library: "/devices/mlx5.so", Interface: device.PCIInterface{
					PCI: device.PCIIdentity{VendorID: 0x15b3, DeviceID: 0xa2dc, ClassID: 0x0200}, BARs: []uint64{1 << 20},
				}}}
			}
			_, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/qemu.pid"}, arch)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "-nic none") || strings.Contains(joined, "-netdev") || strings.Contains(joined, "virtio-net") {
				t.Fatalf("%s native=%t permits implicit networking: %s", arch, native, joined)
			}
			if native && !strings.Contains(joined, "vmctl-pci,id=vm-native-device") {
				t.Fatalf("%s lost the explicit native device: %s", arch, joined)
			}
		}
	}
}
