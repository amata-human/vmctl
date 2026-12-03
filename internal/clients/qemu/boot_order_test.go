// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestDefaultBootOrderFirmwareIndexes(t *testing.T) {
	for _, arch := range []string{"aarch64", "x86_64"} {
		for _, source := range []string{"managed", "native", "egress"} {
			for _, order := range [][]string{{domain.BootNetwork, domain.BootDisk}, {domain.BootDisk, domain.BootNetwork}} {
				t.Run(arch+"/"+source+"/"+order[0], func(t *testing.T) {
					r := StartRequest{Name: "host", Architecture: arch, CPUs: 1, MemoryMiB: 512, DiskPath: "/root.qcow2", BootOrder: order, BootPersistent: true}
					switch source {
					case "managed":
						r.NICs = []NIC{{Tap: "tap0", DeviceID: "provisioning"}}
					case "egress":
						r.AllowEgress = true
					case "native":
						r.Devices = []NativeDevice{{Library: "/model.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x15b3, DeviceID: 0x101d, ClassID: 0x0200}, BARs: []uint64{4096}, PCIROMBytes: 4096}}}
					}
					_, args, err := commandForHost(r, Runtime{PIDFile: "/run/test/qemu.pid"}, "amd64")
					if err != nil {
						t.Fatal(err)
					}
					joined := strings.Join(args, " ")
					disk, network := 1, 2
					if order[0] == domain.BootNetwork {
						disk, network = 2, 1
					}
					rootFound, networkFound := false, false
					for i := 0; i+1 < len(args); i++ {
						if args[i] != "-device" {
							continue
						}
						if strings.Contains(args[i+1], "id=vm-root-device,") {
							rootFound = strings.Contains(args[i+1], fmt.Sprintf("bootindex=%d", disk))
						}
						if strings.Contains(args[i+1], "netdev=") || strings.Contains(args[i+1], "id=vm-native-device,") {
							networkFound = networkFound || strings.Contains(args[i+1], fmt.Sprintf("bootindex=%d", network))
						}
					}
					if !rootFound || !networkFound {
						t.Fatalf("wrong boot order: %s", joined)
					}
					if slices.Contains(args, "-S") {
						t.Fatal("persistent default requires no one-time disarm")
					}
				})
			}
		}
	}
}

func TestOneTimeDiskPausesAndNamesEgressForResetDefault(t *testing.T) {
	r := StartRequest{Name: "host", Architecture: "aarch64", CPUs: 1, MemoryMiB: 512, DiskPath: "/root.qcow2", AllowEgress: true, ResetBootOrder: []string{domain.BootNetwork, domain.BootDisk}}
	_, args, err := commandForHost(r, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "-S") || !strings.Contains(strings.Join(args, " "), "netdev=egress,id="+oneShotNetworkBootDeviceID) {
		t.Fatalf("args=%v", args)
	}
}

type defaultOrderMonitor struct {
	recordingBootIndexMonitor
	updates []string
	fail    error
}

func (m *defaultOrderMonitor) SetBootIndex(_ context.Context, _ string, id string, index int) error {
	m.updates = append(m.updates, fmt.Sprintf("%s=%d", id, index))
	return m.fail
}

func TestOneTimeBootRestoresDefaultBeforeExecution(t *testing.T) {
	for _, test := range []struct {
		selection string
		order     []string
	}{
		{domain.BootDisk, []string{domain.BootNetwork, domain.BootDisk}},
		{domain.BootNetwork, []string{domain.BootNetwork, domain.BootDisk}},
		{domain.BootMedia, []string{domain.BootNetwork, domain.BootDisk}},
		{domain.BootNetwork, []string{domain.BootDisk, domain.BootNetwork}},
	} {
		selection := test.selection
		t.Run(selection+"/"+test.order[0], func(t *testing.T) {
			monitor := &defaultOrderMonitor{}
			client := &Live{Monitor: monitor}
			r := StartRequest{Architecture: "aarch64", DiskPath: "/root.qcow2", NICs: []NIC{{Tap: "tap0", DeviceID: "provisioning"}}, ResetBootOrder: []string{domain.BootNetwork, domain.BootDisk}, BootOnceNetwork: selection == domain.BootNetwork}
			if selection == domain.BootMedia {
				r = mediaBootRequest()
				r.NICs = []NIC{{Tap: "tap0", DeviceID: "provisioning"}}
				r.ResetBootOrder = []string{domain.BootNetwork, domain.BootDisk}
			}
			r.ResetBootOrder = test.order
			r.BeforeGuestStart = func(context.Context) error {
				ids := map[string]string{domain.BootNetwork: "provisioning", domain.BootDisk: "vm-root-device"}
				want := []string{ids[test.order[0]] + "=-1", ids[test.order[1]] + "=-1", ids[test.order[0]] + "=1", ids[test.order[1]] + "=2"}
				if len(monitor.updates) < 4 || !reflect.DeepEqual(monitor.updates[len(monitor.updates)-4:], want) {
					t.Fatalf("updates before execution=%v", monitor.updates)
				}
				return nil
			}
			if err := client.configureOneShotBoot(t.Context(), r, Runtime{}, "amd64"); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(monitor.commands, []string{"cont"}) {
				t.Fatalf("commands=%v", monitor.commands)
			}
		})
	}
}

func TestDefaultBootOrderFailurePreventsExecution(t *testing.T) {
	failure := errors.New("QMP failed")
	monitor := &defaultOrderMonitor{fail: failure}
	client := &Live{Monitor: monitor}
	r := StartRequest{DiskPath: "/root.qcow2", ResetBootOrder: []string{domain.BootNetwork, domain.BootDisk}, BeforeGuestStart: func(context.Context) error { t.Fatal("execution gate called after failed reset setup"); return nil }}
	if err := client.configureOneShotBoot(t.Context(), r, Runtime{}, "amd64"); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if len(monitor.commands) != 0 {
		t.Fatalf("guest resumed: %v", monitor.commands)
	}
}
