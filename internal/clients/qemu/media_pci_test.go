// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"slices"
	"strings"
	"testing"
)

func deviceArgumentIndex(t *testing.T, args []string, fragment string) int {
	t.Helper()
	index := slices.IndexFunc(args, func(argument string) bool { return strings.Contains(argument, fragment) })
	if index < 0 {
		t.Fatalf("missing %q in %s", fragment, strings.Join(args, " "))
	}
	return index
}

// Volumes used to precede the NICs. With a root disk and a config drive
// auto-placed at 0x1 and 0x2, the first volume took 0x3 and QEMU refused to
// start: "slot 3 function 0 not available for virtio-net-pci, in use by
// virtio-blk-pci". Volumes now follow every explicitly addressed device.
func TestVolumesFollowExplicitlyAddressedDevices(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		t.Run(arch, func(t *testing.T) {
			request := StartRequest{Name: "host", Architecture: arch, CPUs: 1, MemoryMiB: 512, VsockCID: 7,
				DiskPath: "/d.qcow2", ConfigDrivePath: "/c.img", AllowEgress: true,
				NICs: []NIC{{Tap: "tap0", MAC: "02:00:00:00:00:01"}},
				Volumes: []Volume{
					{ID: "data", Path: "/data.raw", Serial: "data"},
					{ID: "cfg", Path: "/cfg.raw", Serial: "cfg", ReadOnly: true, Media: true},
				}}
			_, args, err := commandForHost(request, Runtime{}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			first := deviceArgumentIndex(t, args, "id=vm-volume-device-0,")
			for _, explicit := range []string{",netdev=l2", "vhost-vsock-pci,bus=", ",netdev=egress"} {
				if index := deviceArgumentIndex(t, args, explicit); index > first {
					t.Fatalf("volume device precedes %q: %s", explicit, strings.Join(args, " "))
				}
			}
			if deviceArgumentIndex(t, args, "id=vm-volume-device-1,") < first {
				t.Fatalf("volumes were reordered: %s", strings.Join(args, " "))
			}
		})
	}
}

// Firmware connects only boot-order devices. During a one-time media boot the
// other inserted media follow the disk so the booted media can read them.
func TestArmedMediaBootListsOtherMediaAfterDisk(t *testing.T) {
	request := StartRequest{Name: "host", Architecture: "aarch64", CPUs: 1, MemoryMiB: 512, DiskPath: "/d.qcow2",
		BootOnceVolumeID: "os",
		Volumes: []Volume{
			{ID: "os", Path: "/os.raw", Serial: "os", ReadOnly: true, Media: true},
			{ID: "data", Path: "/data.raw", Serial: "data"},
			{ID: "cfg", Path: "/cfg.raw", Serial: "cfg", ReadOnly: true, Media: true},
		}}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"serial=os,bootindex=0", "id=vm-root-device,drive=vm-root-disk,bootindex=1", "serial=cfg,bootindex=12"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	if strings.Count(joined, "bootindex=0") != 1 || strings.Contains(joined, "serial=data,bootindex") {
		t.Fatalf("unexpected one-time media boot order: %s", joined)
	}
}

// Without an armed media boot, media stay out of the boot order, so an
// unbootable disk cannot fall through to an inserted medium; data volumes are
// never listed.
func TestUnarmedBootListsNoMedia(t *testing.T) {
	for _, disk := range []string{"/d.qcow2", ""} {
		t.Run("disk="+disk, func(t *testing.T) {
			request := StartRequest{Name: "host", Architecture: "aarch64", CPUs: 1, MemoryMiB: 512, DiskPath: disk,
				Volumes: []Volume{
					{ID: "os", Path: "/os.raw", Serial: "os", ReadOnly: true, Media: true},
					{ID: "data", Path: "/data.raw", Serial: "data"},
					{ID: "cfg", Path: "/cfg.raw", Serial: "cfg", ReadOnly: true, Media: true},
				}}
			_, args, err := commandForHost(request, Runtime{}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(args, " ")
			for _, serial := range []string{"os", "data", "cfg"} {
				if strings.Contains(joined, "serial="+serial+",bootindex") {
					t.Fatalf("volume %s is in the boot order: %s", serial, joined)
				}
			}
			if disk != "" && !strings.Contains(joined, "id=vm-root-device,drive=vm-root-disk,bootindex=1") {
				t.Fatalf("root disk is not first in the boot order: %s", joined)
			}
		})
	}
}
