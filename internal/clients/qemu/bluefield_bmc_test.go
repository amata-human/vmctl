// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"slices"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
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

func TestPackageDeclaredI2CTarget(t *testing.T) {
	r := StartRequest{BoardType: domain.BlueFieldBMCBoard, Firmware: "boot", DiskPath: "flash", Devices: []NativeDevice{{ID: "inventory", Library: "/lib/fru.so", Interface: device.PCIInterface{I2C: &device.I2CTarget{Bus: 2, Address: 80}}}}}
	_, args, err := commandForHostKVM(r, Runtime{PIDFile: "/run/test/qemu.pid"}, "arm64", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "vmctl-i2c-target,bus=aspeed.i2c.bus.2,address=80,library=/lib/fru.so,config=/run/test/device-0.json") {
		t.Fatal(args)
	}
	r.Devices = append(r.Devices, r.Devices[0])
	if _, _, err := commandForHostKVM(r, Runtime{}, "arm64", false); err == nil {
		t.Fatal("duplicate target accepted")
	}
}

// Exercise both public planning and command emission: direct launches need the
// same domain checks as stack planning, before QEMU receives any arguments.
func TestI2CLaunchValidation(t *testing.T) {
	for _, tc := range []struct {
		name, board, machine, pci string
		target                    device.I2CTarget
		duplicate                 bool
		summary                   string
	}{
		{name: "default board", target: device.I2CTarget{Bus: 2, Address: 0x50}, summary: "board cannot attach the requested I2C target"},
		{name: "explicit generic machine", machine: "virt", target: device.I2CTarget{Bus: 2, Address: 0x50}, summary: "board cannot attach the requested I2C target"},
		{name: "raw AST2600", machine: domain.BlueFieldBMCMachine, target: device.I2CTarget{Bus: 2, Address: 0x50}, summary: "board cannot attach the requested I2C target"},
		{name: "machine named after board profile", machine: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 2, Address: 0x50}, summary: "board cannot attach the requested I2C target"},
		{name: "unavailable bus", board: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 16, Address: 0x50}, summary: "I2C target bus is unavailable"},
		{name: "PCI address", board: domain.BlueFieldBMCBoard, pci: "0000:03:00.0", target: device.I2CTarget{Bus: 2, Address: 0x50}, summary: "I2C attachment cannot have a PCI address"},
		{name: "low address", board: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 2, Address: 7}, summary: "I2C target address is invalid"},
		{name: "high address", board: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 2, Address: 0x78}, summary: "I2C target address is invalid"},
		{name: "onboard EEPROM", board: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 7, Address: 0x50}, summary: "I2C target address is already in use"},
		{name: "onboard sensor", board: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 8, Address: 0x4d}, summary: "I2C target address is already in use"},
		{name: "duplicate", board: domain.BlueFieldBMCBoard, target: device.I2CTarget{Bus: 2, Address: 0x50}, duplicate: true, summary: "I2C target address is already in use"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := StartRequest{BoardType: tc.board, MachineType: tc.machine, Architecture: "aarch64", Firmware: "boot", DiskPath: "flash", Devices: []NativeDevice{{ID: "inventory", PCIAddress: tc.pci, Interface: device.PCIInterface{I2C: &tc.target}}}}
			if tc.duplicate {
				request.Devices = append(request.Devices, request.Devices[0])
				request.Devices[1].ID = "second"
			}
			_, planErr := planHardwareForHost(request, "arm64")
			executable, args, commandErr := commandForHostKVM(request, Runtime{}, "arm64", false)
			if planErr == nil || commandErr == nil || planErr.Error() != commandErr.Error() || executable != "" || len(args) != 0 {
				t.Fatalf("plan = %v; command = %s %v, %v", planErr, executable, args, commandErr)
			}
			d := diagnostic.Primary(planErr)
			if d == nil || d.Summary != tc.summary {
				t.Fatalf("diagnostic = %v", planErr)
			}
			if tc.board == "" {
				want := "board cannot attach the requested I2C target\n  binding: inventory\n  board: default (no board profile)\n  bus: 2\n  address: 0x50\n  required board: bluefield3-bmc"
				if tc.machine != "" {
					want += "\n  machine type: " + tc.machine
				}
				if !diagnostic.IsCode(planErr, diagnostic.CodeInvalidInput) || planErr.Error() != want {
					t.Fatalf("error = %v; want %s", planErr, want)
				}
			}
		})
	}
}

func TestI2CUnnamedDeviceIdentity(t *testing.T) {
	newDevice := func(id string) NativeDevice {
		return NativeDevice{ID: id, Interface: device.PCIInterface{I2C: &device.I2CTarget{Bus: 2, Address: 0x50}}}
	}
	t.Run("single unnamed target", func(t *testing.T) {
		request := StartRequest{BoardType: domain.BlueFieldBMCBoard, Firmware: "boot", DiskPath: "flash", Devices: []NativeDevice{newDevice("")}}
		if _, err := PlanHardware(request); err != nil {
			t.Fatal(err)
		}
		_, args, err := commandForHostKVM(request, Runtime{}, "arm64", false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(args, "vmctl-i2c-target,bus=aspeed.i2c.bus.2,address=80,library=,config=device-0.json") {
			t.Fatalf("missing unnamed I2C target in %v", args)
		}
	})
	for _, tc := range []struct {
		name, firstID, secondID, owner, binding string
	}{
		{"both unnamed", "", "", "device-index:0", "device-index:1"},
		{"unnamed owner", "", "inventory", "device-index:0", "inventory"},
		{"unnamed claimant", "inventory", "", "inventory", "device-index:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := StartRequest{BoardType: domain.BlueFieldBMCBoard, Firmware: "boot", DiskPath: "flash", Devices: []NativeDevice{newDevice(tc.firstID), newDevice(tc.secondID)}}
			_, planErr := PlanHardware(request)
			executable, args, commandErr := commandForHostKVM(request, Runtime{}, "arm64", false)
			want := "I2C target address is already in use\n  binding: " + tc.binding + "\n  board: bluefield3-bmc\n  bus: 2\n  address: 0x50\n  conflicting owner: " + tc.owner
			for _, err := range []error{planErr, commandErr} {
				if !diagnostic.IsCode(err, diagnostic.CodeConflict) || err.Error() != want {
					t.Fatalf("error = %v; want %s", err, want)
				}
			}
			if executable != "" || len(args) != 0 {
				t.Fatal("invalid launch produced a QEMU command")
			}
		})
	}
}
