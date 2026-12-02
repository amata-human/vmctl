// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
	"slices"
	"strings"
	"testing"
)

func TestBlueFieldBoardFlashAndManagementNIC(t *testing.T) {
	r := StartRequest{BoardType: domain.BlueFieldBMCBoard, Name: "bmc", Architecture: "aarch64", MachineType: domain.BlueFieldBMCMachine + ",fmc-model=mx66u51235f", Firmware: "test,firmware", DiskPath: "disk.qcow2", NICs: []NIC{{DeviceID: "nic-device-0", Tap: "tap0", MAC: "02:00:00:00:00:42"}}, ObserveLifecycle: true}
	executable, args, err := commandForHostKVM(r, Runtime{QMPPath: "qmp", ConsolePath: "console", SerialPath: "log"}, "arm64", true)
	if err != nil {
		t.Fatal(err)
	}
	if executable != "qemu-system-aarch64" {
		t.Fatal(executable)
	}
	for _, want := range []string{r.MachineType, "if=mtd,format=raw,snapshot=on,file=test,,firmware", "if=none,id=bmc-rw,format=qcow2,file=disk.qcow2", "mx66l1g45g,bus=ssi.2,drive=bmc-rw", "tap,ifname=tap0,script=no,downscript=no,id=nic-device-0,mac=02:00:00:00:00:42", "-S"} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing %q in %v", want, args)
		}
	}
	if strings.Contains(strings.Join(args, " "), "virtio") {
		t.Fatalf("unexpected PCI frontend in %v", args)
	}
}

func TestRawAST2600MachineUsesGenericLaunch(t *testing.T) {
	r := StartRequest{Name: "generic", Architecture: "aarch64", MachineType: domain.BlueFieldBMCMachine, DiskPath: "disk.qcow2", GuestAgent: true}
	planned, err := planHardwareForHost(r, "arm64")
	if err != nil || !planned.GuestAgent || planned.Hardware == nil {
		t.Fatalf("generic hardware planning: guest agent %t, hardware %#v, error %v", planned.GuestAgent, planned.Hardware, err)
	}
	_, args, err := commandForHostKVM(r, Runtime{}, "arm64", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(args, " "), "bmc-rw") {
		t.Fatalf("raw machine selected board flash: %v", args)
	}
}

func TestBlueFieldDisconnectedNICStartsPaused(t *testing.T) {
	for _, down := range []bool{true, false} {
		r := StartRequest{BoardType: domain.BlueFieldBMCBoard, MachineType: domain.BlueFieldBMCMachine, Firmware: "boot", DiskPath: "flash", NICs: []NIC{{Tap: "tap0", LinkDown: down}}}
		_, args, err := commandForHostKVM(r, Runtime{}, "arm64", false)
		if err != nil || slices.Contains(args, "-S") != down {
			t.Fatalf("LinkDown=%v: args=%v err=%v", down, args, err)
		}
	}
}

func TestBlueFieldBoardUsesOnboardUSBController(t *testing.T) {
	r := StartRequest{BoardType: domain.BlueFieldBMCBoard, MachineType: domain.BlueFieldBMCMachine, Firmware: "boot", DiskPath: "flash", Devices: []NativeDevice{{ID: "test", Library: "/test/device.so", Interface: device.PCIInterface{USBEndpoint: true}}}}
	_, args, err := blueFieldBMCCommand(r, Runtime{PIDFile: "/run/test/qemu.pid"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "usb-redir,id=native-usb-0,chardev=native-usb-0,bus=usb-bus.0") || strings.Contains(strings.Join(args, " "), "qemu-xhci") {
		t.Fatalf("unexpected board USB placement: %v", args)
	}
	r.Devices[0].Interface.USBParameter = "select_usb"
	if _, _, err = blueFieldBMCCommand(r, Runtime{}); err == nil {
		t.Fatal("board accepted a PCI function")
	}
}
