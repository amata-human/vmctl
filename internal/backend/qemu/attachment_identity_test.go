// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"testing"

	vmbackend "github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestStartRequestRetainsNamedAttachmentIdentity(t *testing.T) {
	five := 5
	machine := domain.Machine{
		NICs: []domain.MachineNIC{
			{AttachmentName: "left", AttachmentID: "named:left", NetworkID: "shared", Slot: 2, MAC: "02:00:00:00:00:02"},
			{LinkDown: true, AttachmentName: "right", AttachmentID: "named:right", NetworkID: "shared", Slot: 5, MAC: "02:00:00:00:00:05"},
		},
		Volumes: []domain.VolumeAttachment{{AttachmentName: "data", AttachmentSlot: &five, VolumeID: "disk-id", Path: "/data.raw"}},
		Devices: []domain.DeviceAttachment{{Name: "accelerator", Port: "pci0", PCIAddress: "0000:05:00.0", Descriptor: domain.DeviceDescriptor{Ports: map[string]device.PCIInterface{"pci0": {}}}}},
	}
	var err error
	machine.Hardware, err = pciplan.Plan("node", []pciplan.Device{{ID: "device:accelerator", Requested: "0000:05:00.0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	attachment := domain.NetworkAttachment{NICs: []domain.NICAttachment{
		{AttachmentID: "named:right", NetworkID: "shared", Tap: "right-tap"},
		{AttachmentID: "named:left", NetworkID: "shared", Tap: "left-tap"},
	}}
	request := startRequest(machine, attachment, vmbackend.StartOptions{})
	if len(request.NICs) != 2 || request.NICs[0].Slot != 5 || request.NICs[0].MAC != machine.NICs[1].MAC || request.NICs[1].Slot != 2 || request.NICs[1].MAC != machine.NICs[0].MAC {
		t.Fatalf("same-network attachments were collapsed: %+v", request.NICs)
	}
	if !request.NICs[0].LinkDown || request.NICs[1].LinkDown {
		t.Fatalf("saved carrier state applied to the wrong named attachment: %+v", request.NICs)
	}
	if request.Volumes[0].AttachmentSlot == nil || *request.Volumes[0].AttachmentSlot != 5 {
		t.Fatalf("disk identity dropped: %+v", request.Volumes[0])
	}
	if request.Hardware != machine.Hardware {
		t.Fatal("persisted hardware layout dropped")
	}
	if request.Devices[0].PCIAddress != "0000:05:00.0" || request.Devices[0].ID != "accelerator" {
		t.Fatalf("device identity dropped: %+v", request.Devices[0])
	}
}
