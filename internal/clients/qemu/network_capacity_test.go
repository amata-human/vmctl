// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"fmt"
	"strings"
	"testing"
)

func TestSwitchPortPoolHasDistinctPCIBusesAndValidEgress(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		for _, native := range []string{"none", "automatic", "explicit"} {
			t.Run(fmt.Sprintf("%s/native=%s", arch, native), func(t *testing.T) {
				request := StartRequest{Architecture: arch, CPUs: 2, MemoryMiB: 2048, AllowEgress: true}
				for i := 0; i < 64; i++ {
					request.NICs = append(request.NICs, NIC{Slot: i, Tap: fmt.Sprintf("tap%d", i)})
				}
				if native != "none" {
					request.Devices = multipleNativeDevices(1)
					if native == "explicit" {
						request.Devices[0].PCIAddress = "0000:03:00.0"
					}
				}
				_, args, err := commandForHost(request, Runtime{PIDFile: "/run/vm/test/qemu.pid"}, arch)
				if err != nil {
					t.Fatal(err)
				}
				joined := strings.Join(args, " ")
				for i := 0; i < 64; i++ {
					if !strings.Contains(joined, fmt.Sprintf("id=nic-device-%d,bus=vm-pci-bus-", i)) {
						t.Fatalf("missing port %d: %s", i, joined)
					}
				}
				if !strings.Contains(joined, ",netdev=egress") {
					t.Fatalf("invalid management address: %s", joined)
				}
				addresses := map[string]string{}
				chassis := map[string]string{}
				for i, arg := range args {
					if i == 0 || args[i-1] != "-device" {
						continue
					}
					fields := strings.Split(arg, ",")
					bus, addr, ch := "pcie.0", "", ""
					for _, f := range fields {
						if strings.HasPrefix(f, "bus=") {
							bus = strings.TrimPrefix(f, "bus=")
						}
						if strings.HasPrefix(f, "addr=") {
							addr = strings.TrimPrefix(f, "addr=")
						}
						if strings.HasPrefix(f, "chassis=") {
							ch = strings.TrimPrefix(f, "chassis=")
						}
					}
					if addr != "" {
						if !strings.Contains(addr, ".") {
							addr += ".0"
						}
						key := bus + ":" + addr
						if prev, ok := addresses[key]; ok {
							t.Fatalf("PCI collision: %s and %s", prev, arg)
						}
						addresses[key] = arg
					}
					if ch != "" {
						if prev, ok := chassis[ch]; ok {
							t.Fatalf("chassis collision: %s and %s", prev, arg)
						}
						chassis[ch] = arg
					}
				}
			})
		}
	}
}
