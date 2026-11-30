// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestNativeDeviceUsesPCIAndPrivateLaunchFile(t *testing.T) {
	r := StartRequest{Architecture: "x86_64", CPUs: 1, MemoryMiB: 512, Devices: []NativeDevice{{Library: "/devices/a,b.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 5555, DeviceID: 49875, ClassID: 2176, Revision: 255}, BARs: []uint64{1 << 20}}}}}
	_, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/one/qemu.pid"}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"pcie-root-port,id=vm-pci-bus-1", "vmctl-pci,id=vm-native-device", "library=/devices/a,,b.so", "config=/run/vm/one/device-0.json", "vendor-id=5555,device-id=49875,class-id=2176,revision=255,bar0-size=1048576"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, forbidden := range []string{"virtio-serial", "vfio-user", "private_key", "certificate"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("unexpected %s", forbidden)
		}
	}
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	}()
	out := filepath.Join(path, nativeConfigName(0))
	target := filepath.Join(t.TempDir(), "untouched")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, out); err != nil {
		t.Fatal(err)
	}
	if err := writeDeviceConfiguration(dir, path, nativeConfigName(0), []byte("private launch data")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("permissions=%v", info.Mode())
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original" {
		t.Fatal("launch file followed a symlink")
	}
	if err := removeDeviceConfigurations(dir, path, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("private launch file remains: %v", err)
	}
}

func TestNativeDeviceRejectsUnsupportedGuest(t *testing.T) {
	_, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{}}}, Runtime{}, "aarch64", "q35")
	want := "native PCI devices require x86_64 q35 or aarch64 virt guests"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v", err)
	}
}

func TestNativeDeviceEmitsEveryBAR(t *testing.T) {
	p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 4660, DeviceID: 4593, ClassID: 512, Revision: 2}, BARs: []uint64{4096, 8192, 16384, 32768, 65536, 131072}}
	args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, "aarch64", "virt")
	if err != nil {
		t.Fatal(err)
	}
	want := "vendor-id=4660,device-id=4593,class-id=512,revision=2,bar0-size=4096,bar1-size=8192,bar2-size=16384,bar3-size=32768,bar4-size=65536,bar5-size=131072"
	if !strings.Contains(strings.Join(args, " "), want) {
		t.Fatalf("arguments lost an interface field: %v", args)
	}
	p.BARs[1] = 0
	if _, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{}, "aarch64", "virt"); err == nil {
		t.Fatal("invalid layout reached QEMU")
	}
}

func TestNativeDMARequiresPortOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, DMA: enabled}
		args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, "aarch64", "virt")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(args, " "), ",dma=on") != enabled {
			t.Fatalf("DMA opt-in lost: enabled=%v arguments=%v", enabled, args)
		}
	}
}

func TestNativeInterruptArguments(t *testing.T) {
	for _, tc := range []struct {
		name    string
		vectors uint32
		noINTx  bool
	}{
		{"legacy", 0, false}, {"polling", 0, true}, {"MSI-X", 64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, NoINTx: tc.noINTx, MSIXVectors: tc.vectors}
			args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, "aarch64", "virt")
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(args, " ")
			if strings.Contains(got, ",no-intx=on") != tc.noINTx || strings.Contains(got, ",msix-vectors=64") != (tc.vectors == 64) {
				t.Fatalf("interrupt declaration lost: %s", got)
			}
		})
	}
}

func TestNativePCIVendorArguments(t *testing.T) {
	for _, size := range []uint32{0, 24} {
		p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, PCIVendorBytes: size}
		args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, "aarch64", "virt")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(args, " "), ",pci-vendor-bytes=24") != (size == 24) {
			t.Fatalf("capability declaration lost: %v", args)
		}
	}
}

func TestNativePCIVPDArguments(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		machine := "q35"
		if arch == "aarch64" {
			machine = "virt"
		}
		for _, size := range []uint32{0, 256} {
			p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, PCIVPDBytes: size}
			args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, arch, machine)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.Join(args, " "), ",pci-vpd-bytes=256") != (size == 256) {
				t.Fatalf("VPD declaration lost: %v", args)
			}
		}
	}
}

func TestNativeSRIOVArguments(t *testing.T) {
	p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, DMA: true, NoINTx: true, MSIXVectors: 4, DeferredReady: true, SRIOV: &device.SRIOV{TotalVFs: 255, DeviceID: 3, Dynamic: true}}
	args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, "aarch64", "virt")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	for _, want := range []string{",sriov-vfs=255,vf-device-id=3", ",dynamic-vfs=on", ",deferred-ready=on", ",msix-vectors=4", ",dma=on"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s: %v", want, args)
		}
	}
}

func TestNativeEventsRequirePortOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, Events: enabled}
		args, err := nativeDeviceArguments(StartRequest{Devices: []NativeDevice{{Library: "/devices/model.so", Interface: p}}}, Runtime{PIDFile: "/run/vm/qemu.pid"}, "aarch64", "virt")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(args, " "), ",events=on") != enabled {
			t.Fatalf("event opt-in lost: %v", args)
		}
	}
}

func TestNativeBAR64MaskReachesFrontend(t *testing.T) {
	r := StartRequest{Architecture: "aarch64", CPUs: 1, MemoryMiB: 512, Devices: []NativeDevice{{Library: "/devices/large.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096, 4096, 512 << 20, 0}, BAR64Mask: 4}}}}
	_, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/one/qemu.pid"}, "arm64")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bar2-size=536870912", "bar3-size=0", "bar64-mask=4"} {
		if !strings.Contains(strings.Join(args, " "), want) {
			t.Fatal("missing", want, args)
		}
	}
}
