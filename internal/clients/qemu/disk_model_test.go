// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"github.com/NVIDIA/vmctl/internal/domain"
	"slices"
	"strings"
	"testing"
)

func TestNVMeRootPreservesManagedMediaAndNativePlacement(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		t.Run(arch, func(t *testing.T) {
			request := mediaBootRequest()
			request.Architecture = arch
			request.Disk.Controller = "nvme"
			request.ConfigDrivePath = "/config.raw"
			request.Devices = multipleNativeDevices(2)
			request.Devices[0].PCIAddress = "0000:01:00.0"
			request.Devices[1].PCIAddress = "0000:02:00.0"
			for _, media := range []string{"installer", ""} {
				request.BootOnceVolumeID = media
				_, args, err := commandForHost(request, Runtime{PIDFile: "/run/vm/test/qemu.pid"}, "amd64")
				if err != nil {
					t.Fatal(err)
				}
				joined := strings.Join(args, " ")
				for _, want := range []string{
					"nvme,id=vm-root-device,drive=vm-root-disk,serial=vmctl-root,bootindex=1",
					"file=/config.raw,if=none,id=vm-config-disk,format=raw,readonly=on",
					"virtio-blk-pci,id=vm-config-device,drive=vm-config-disk,bus=",
					"vm-volume-device-0,drive=vm-volume-0,serial=data",
					"bus=vm-pci-bus-1,addr=0x0.0,", "bus=vm-pci-bus-2,addr=0x0.0,",
				} {
					if !strings.Contains(joined, want) {
						t.Fatalf("missing %q in %s", want, joined)
					}
				}
				if strings.Contains(joined, "iothread,id=vm-root-io") || strings.Contains(joined, "virtio-blk-pci,id=vm-root-device") {
					t.Fatalf("NVMe root also configured as virtio: %s", joined)
				}
				if strings.Contains(joined, "serial=media-slot,bootindex=0") != (media != "") {
					t.Fatalf("incorrect boot-once ordering: %s", joined)
				}
			}
		})
	}
}

func TestDiskModelDefaultAndExplicitVirtioCommandsMatch(t *testing.T) {
	request := StartRequest{Architecture: "aarch64", DiskPath: "/root.qcow2"}
	_, legacy, err := commandForHost(request, Runtime{}, "arm64")
	if err != nil {
		t.Fatal(err)
	}
	request.Disk.Controller = "virtio-blk-pci"
	_, explicit, err := commandForHost(request, Runtime{}, "arm64")
	if err != nil || strings.Join(legacy, " ") != strings.Join(explicit, " ") {
		t.Fatalf("explicit default changes launch: %v", err)
	}
	request.Disk.Controller = "nvme,drive=other"
	if _, _, err := commandForHost(request, Runtime{}, "arm64"); err == nil {
		t.Fatal("invalid disk frontend accepted")
	}
}

func TestNVMeRootFollowsNetworkBoot(t *testing.T) {
	for _, arch := range []string{"aarch64", "x86_64"} {
		request := StartRequest{Name: "dpu", Architecture: arch, DiskPath: "/root.qcow2", Disk: domain.DiskAttachment{Controller: "nvme"}, BootOnceNetwork: true, NICs: []NIC{{Tap: "vmtdpu"}}}
		_, args, err := commandForHost(request, Runtime{}, "amd64")
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		networkFirst := false
		for _, arg := range args {
			if strings.Contains(arg, "netdev=l2") && strings.Contains(arg, "bootindex=1") {
				networkFirst = true
			}
		}
		if !networkFirst {
			t.Fatalf("%s network is not first: %s", arch, joined)
		}
		for _, want := range []string{"nvme,id=vm-root-device,drive=vm-root-disk,serial=vmctl-root,bootindex=2", "-boot strict=on"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s missing %q: %s", arch, want, joined)
			}
		}
	}
}

func TestNVMeRootUsesPersistedPCIPlacement(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		t.Run(arch, func(t *testing.T) {
			request := mediaBootRequest()
			request.Architecture = arch
			request.Disk.Controller = "nvme"
			planned, err := planHardwareForHost(request, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			request.Hardware = planned.Hardware
			placement := pciArguments(request.Hardware)["root-disk"]
			if placement == "" {
				t.Fatal("root disk has no PCI placement")
			}
			_, args, err := commandForHost(request, Runtime{}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			want := "nvme,id=vm-root-device,drive=vm-root-disk,serial=vmctl-root,bootindex=1" + placement
			if !slices.Contains(args, want) {
				t.Fatalf("missing persisted root placement %q in %v", want, args)
			}
		})
	}
}

func TestVolumeAttachmentControllersKeepBackingAndPCIIdentity(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		t.Run(arch, func(t *testing.T) {
			request := mediaBootRequest()
			request.Architecture = arch
			request.ConfigDrivePath = "/config.raw"
			request.Volumes[0].Controller = "nvme"
			request.Volumes[0].ReadOnly = true
			planned, err := planHardwareForHost(request, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			request.Hardware = planned.Hardware
			_, args, err := commandForHost(request, Runtime{}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			placement := pciArguments(planned.Hardware)
			for _, want := range []string{
				"file=/data.raw,if=none,id=vm-volume-0,format=raw,readonly=on",
				"nvme,id=vm-volume-device-0,drive=vm-volume-0,serial=data" + placement["volume:data"],
				"virtio-blk-pci,id=vm-volume-device-1,drive=vm-volume-1,serial=media-slot,bootindex=0" + placement["volume:installer"],
				"virtio-blk-pci,id=vm-config-device,drive=vm-config-disk" + placement["config-drive"],
			} {
				if !slices.Contains(args, want) {
					t.Fatalf("missing %q in %v", want, args)
				}
			}
			if !strings.Contains(strings.Join(args, " "), "virtio-blk-pci,id=vm-root-device") {
				t.Fatal("named attachment changed primary controller")
			}
			request.Volumes[0].Controller = "virtio-blk-pci"
			_, args, err = commandForHost(request, Runtime{}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			want := "virtio-blk-pci,id=vm-volume-device-0,drive=vm-volume-0,serial=data" + placement["volume:data"]
			if !slices.Contains(args, want) {
				t.Fatalf("controller change lost attachment identity: %v", args)
			}
			request.Volumes[0].Controller = "nvme,drive=other"
			_, _, err = commandForHost(request, Runtime{}, "amd64")
			wantError := "disk attachment controller is not supported\n  machine: node\n  attachment: volume:data\n  received controller: nvme,drive=other\n  supported controllers: virtio-blk-pci, nvme"
			if err == nil || err.Error() != wantError {
				t.Fatalf("error=%v, want %q", err, wantError)
			}
		})
	}
}
