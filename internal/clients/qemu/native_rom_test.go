// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func romDevice(class uint16) NativeDevice {
	return NativeDevice{Library: "/devices/rom.so", Interface: device.PCIInterface{
		PCI:  device.PCIIdentity{VendorID: 0x15b3, DeviceID: 0xa2dc, ClassID: class},
		BARs: []uint64{4096}, PCIROMBytes: 262144, DeferredReady: true,
	}}
}

func TestNativeROMNetworkBootUsesStockFirmwareAndNoOrdinaryNIC(t *testing.T) {
	for _, arch := range []string{"aarch64", "x86_64"} {
		r := StartRequest{Architecture: arch, CPUs: 1, MemoryMiB: 512, DiskPath: "/blank.qcow2", Firmware: "/stock.fd", BootOnceNetwork: true,
			Devices: []NativeDevice{romDevice(0x0100), romDevice(0x0200), romDevice(0x0200)}}
		_, args, err := commandForHost(r, Runtime{PIDFile: "/run/vm/qemu.pid"}, "arm64")
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{"-bios /stock.fd", "-nic none", "pci-rom-bytes=262144", "drive=vm-root-disk,bootindex=2", "-S"} {
			if !strings.Contains(joined, want) {
				t.Errorf("%s: missing %s", arch, want)
			}
		}
		bootCount := 0
		for _, arg := range args {
			if strings.Contains(arg, "bootindex=1") {
				bootCount++
				if !strings.HasPrefix(arg, "vmctl-pci,id=vm-native-device-1,") {
					t.Fatalf("wrong boot device: %s", arg)
				}
			}
		}
		if bootCount != 1 || slices.Contains(args, "-netdev") {
			t.Fatalf("wrong network boot configuration: %v", args)
		}
		r.BootOnceNetwork = false
		_, args, err = commandForHost(r, Runtime{PIDFile: "/run/vm/qemu.pid"}, "arm64")
		if err != nil {
			t.Fatal(err)
		}
		for _, arg := range args {
			if strings.HasPrefix(arg, "vmctl-pci,") && strings.Contains(arg, "bootindex=") {
				t.Fatalf("ordinary disk boot acquired a network override: %s", arg)
			}
		}
	}
}

type nativeReadyMonitor struct {
	events   []string
	attempts int
	fail     error
	cancel   context.CancelFunc
}

func (m *nativeReadyMonitor) NativeReady(ctx context.Context, _, id string) (bool, error) {
	m.events = append(m.events, "ready:"+id)
	m.attempts++
	if m.cancel != nil {
		m.cancel()
		return false, nil
	}
	return m.attempts > 1, m.fail
}
func (m *nativeReadyMonitor) Execute(_ context.Context, _, command string) error {
	m.events = append(m.events, command)
	return nil
}
func (m *nativeReadyMonitor) HumanMonitorCommand(context.Context, string, string) (string, error) {
	return "", errors.New("unexpected monitor command")
}
func (m *nativeReadyMonitor) SetBootIndex(_ context.Context, _, id string, index int) error {
	if index != -1 {
		return errors.New("unexpected boot index")
	}
	m.events = append(m.events, "disarm:"+id)
	return nil
}

func TestNativeReadinessPrecedesBootDisarmAndCPUStart(t *testing.T) {
	monitor := &nativeReadyMonitor{}
	c := Live{Monitor: monitor}
	r := StartRequest{Architecture: "aarch64", DiskPath: "/blank.qcow2", BootOnceNetwork: true, Devices: []NativeDevice{romDevice(0x0200), romDevice(0x0100)}}
	if err := c.configureOneShotBoot(t.Context(), r, Runtime{QMPPath: "/qmp"}, "arm64"); err != nil {
		t.Fatal(err)
	}
	want := []string{"ready:vm-native-device", "ready:vm-native-device", "ready:vm-native-device-1", "disarm:vm-native-device", "cont"}
	if !reflect.DeepEqual(monitor.events, want) {
		t.Fatalf("events = %v, want %v", monitor.events, want)
	}
}

func TestNativeReadinessFailureNeverStartsCPUs(t *testing.T) {
	for _, cancellation := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		cause := errors.New("device readiness unavailable")
		monitor := &nativeReadyMonitor{fail: cause}
		if cancellation {
			monitor.cancel = cancel
			cause = context.Canceled
		}
		c := Live{Monitor: monitor}
		err := c.configureOneShotBoot(ctx, StartRequest{Devices: []NativeDevice{romDevice(0x0200)}}, Runtime{QMPPath: "/qmp"}, "arm64")
		cancel()
		if !errors.Is(err, cause) {
			t.Fatalf("cause lost: %v", err)
		}
		if !reflect.DeepEqual(monitor.events, []string{"ready:vm-native-device"}) {
			t.Fatalf("started CPU after failed initialization: %v", monitor.events)
		}
	}
}
