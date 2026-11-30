// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"fmt"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestExplicitNativePlacementReservesBusesBeforeNICs(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		r := StartRequest{Architecture: arch, Devices: multipleNativeDevices(4), AllowEgress: true}
		r.Devices[1].PCIAddress = "0000:03:00.0"
		_, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/test/qemu.pid"}, arch)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		for i, bus := range []int{1, 3, 2, 4} {
			want := fmt.Sprintf("vmctl-pci,id=%s,bus=vm-pci-bus-%d,addr=0x0.0,", nativeDeviceID(i), bus)
			if !strings.Contains(joined, want) {
				t.Fatalf("missing %s", want)
			}
		}
		// Empty ports consume guest MSI vectors too: materializing all 255
		// buses prevents a one-vCPU guest from initializing its disks.
		if got := strings.Count(joined, "pcie-root-port,"); got > 16 {
			t.Fatalf("small inventory materialized %d root ports", got)
		}
	}
}

func TestExplicitNativePlacementRelocatesAutomaticNICs(t *testing.T) {
	r := StartRequest{Architecture: "aarch64", Devices: multipleNativeDevices(1), AllowEgress: true}
	r.Devices[0].PCIAddress = "0000:20:05.0"
	for i := 0; i < 64; i++ {
		r.NICs = append(r.NICs, NIC{Slot: i, Tap: fmt.Sprintf("tap%d", i)})
	}
	_, args, err := commandForHost(r, Runtime{}, "aarch64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "pci-bridge,id=vm-pci-bus-32,chassis_nr=32,shpc=off,") || strings.Contains(joined, "pxb-pcie,id=vm-pci-bus-32,") {
		t.Fatal("nonzero slot must use a downstream bridge, not an expander root")
	}
}

func TestMultifunctionNativePlacement(t *testing.T) {
	r := StartRequest{Devices: multipleNativeDevices(2)}
	// Binding order must not determine PCI realization order.
	r.Devices[0].PCIAddress = "0000:01:00.1"
	r.Devices[1].PCIAddress = "0000:01:00.0"
	args, err := nativeDeviceArguments(r, Runtime{PIDFile: "/run/vm/test/qemu.pid"}, "aarch64", "virt")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	pf0 := "vmctl-pci,id=vm-native-device-1,bus=vm-pci-bus-1,addr=0x0.0,"
	pf1 := "vmctl-pci,id=vm-native-device,bus=vm-pci-bus-1,addr=0x0.1,"
	if !strings.Contains(joined, pf0) || !strings.Contains(joined, pf1) || strings.Index(joined, pf0) > strings.Index(joined, pf1) {
		t.Fatalf("incorrect PF placement/order: %s", joined)
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "vmctl-pci,") && !strings.Contains(arg, ",multifunction=on") {
			t.Fatalf("missing multifunction: %s", arg)
		}
	}
}

func TestMultifunctionVFRanges(t *testing.T) {
	r := StartRequest{Devices: multipleNativeDevices(2)}
	for i := range r.Devices {
		r.Devices[i].PCIAddress = fmt.Sprintf("0000:01:00.%d", i)
		r.Devices[i].Interface = device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, DMA: true, NoINTx: true, MSIXVectors: 4, SRIOV: &device.SRIOV{TotalVFs: 16, DeviceID: 3}}
	}
	args, err := nativeDeviceArguments(r, Runtime{PIDFile: "/run/vm/test/qemu.pid"}, "aarch64", "virt")
	if err != nil {
		t.Fatal(err)
	}
	// PF0 VFs use devfn 8..23; PF1 VFs use 24..39 (offset 23 from PF1).
	joined := strings.Join(args, " ")
	for _, want := range []string{",vf-offset=8", ",vf-offset=23"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s: %s", want, joined)
		}
	}
	r.Devices[0].Interface.SRIOV.TotalVFs = 248
	_, err = nativeDeviceArguments(r, Runtime{}, "aarch64", "virt")
	want := "PCI topology is exhausted\n  device: device-index:1\n  PF address: 0000:01:00.1\n  requested VF functions: 16\n  bus functions: 256\n  reason: no contiguous PCI functions for the requested VFs\n  hint: free PCI functions or place the device on another bus"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v want %s", err, want)
	}
}
