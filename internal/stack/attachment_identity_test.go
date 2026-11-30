// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/pciplan"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinespec"
)

func TestNamedNICPlanAllowsEarlierInsertionAndReorder(t *testing.T) {
	machine := domain.Machine{Name: "node", NICs: []domain.MachineNIC{
		{AttachmentName: "z", AttachmentID: "saved-z", Slot: 5, NetworkID: "shared", NetworkName: "shared", MAC: "02:00:00:00:00:05"},
		{AttachmentName: "m", AttachmentID: "saved-m", Slot: 2, NetworkID: "shared", NetworkName: "shared", MAC: "02:00:00:00:00:02"},
	}}
	spec := machinespec.ResolvedMachineSpec{NICs: []domain.MachineNIC{{AttachmentName: "a", NetworkID: "shared", NetworkName: "shared", MAC: "02:00:00:00:00:01"}, machine.NICs[1], machine.NICs[0]}}
	plan, err := planStackMachineNICs(spec, machine)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.additions) != 1 || plan.desired[1] != machine.NICs[1] || plan.desired[2] != machine.NICs[0] {
		t.Fatalf("named plan changed retained NICs: %+v", plan)
	}
	spec.NICs = []domain.MachineNIC{machine.NICs[1], machine.NICs[0]}
	plan, err = planStackMachineNICs(spec, machine)
	if err != nil {
		t.Fatal(err)
	}
	if plan.membershipChanged || plan.recycle {
		t.Fatalf("reordering changed membership: %+v", plan)
	}
}

func TestNamedDiskAndDeviceComparisonUsesIdentity(t *testing.T) {
	disks := []domain.VolumeAttachment{{AttachmentName: "z", VolumeID: "one"}, {AttachmentName: "a", VolumeID: "two"}}
	if !sameVolumeAttachments(disks, []domain.VolumeAttachment{disks[1], disks[0]}) {
		t.Fatal("disk map order caused drift")
	}
	changed := append([]domain.VolumeAttachment(nil), disks...)
	changed[0].AttachmentName = "renamed"
	if sameVolumeAttachments(disks, changed) {
		t.Fatal("disk rename silently adopted old identity")
	}
	devices := []domain.DeviceAttachment{{Name: "z", DeviceID: "one"}, {Name: "a", DeviceID: "two"}}
	if !sameDeviceAttachments(devices, []domain.DeviceAttachment{devices[1], devices[0]}) {
		t.Fatal("device map order caused drift")
	}
	devices[0].PCIAddress = "0000:01:00.0"
	if sameDeviceAttachments(devices, []domain.DeviceAttachment{{Name: "z", DeviceID: "one"}, devices[1]}) {
		t.Fatal("explicit placement difference was ignored")
	}
}

func TestNamedDiskComparisonIncludesController(t *testing.T) {
	saved := []domain.VolumeAttachment{{AttachmentName: "data", VolumeID: "volume"}}
	desired := []domain.VolumeAttachment{{AttachmentName: "data", VolumeID: "volume", Controller: domain.DefaultDiskController}}
	if !sameVolumeAttachments(desired, saved) {
		t.Fatal("equivalent default controller caused drift")
	}
	desired[0].Controller = "nvme"
	if sameVolumeAttachments(desired, saved) {
		t.Fatal("changed controller was ignored")
	}
}

func TestNamedNICPlanRecyclesWhenPersistedLiveCapacityIsExhausted(t *testing.T) {
	machine := domain.Machine{Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{
		NetworkTopologyVersion: pciplan.NetworkTopologyVersion,
		Hardware:               &pciplan.Layout{Buses: []pciplan.Bus{{Number: 1}, {Number: 2, Dormant: true}}},
	}}
	spec := machinespec.ResolvedMachineSpec{NICs: []domain.MachineNIC{{AttachmentName: "first", NetworkID: "one"}}}
	plan, err := planStackMachineNICs(spec, machine)
	if err != nil {
		t.Fatal(err)
	}
	if plan.recycle {
		t.Fatal("available live position should allow live attachment")
	}
	spec.NICs = append(spec.NICs, domain.MachineNIC{AttachmentName: "second", NetworkID: "two"})
	plan, err = planStackMachineNICs(spec, machine)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.recycle {
		t.Fatal("exhausted live positions must recycle the machine")
	}
}
