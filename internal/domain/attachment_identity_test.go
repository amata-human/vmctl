// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestNamedNICIdentitySurvivesReorderInsertionAndRemoval(t *testing.T) {
	saved := []MachineNIC{
		{AttachmentName: "z", AttachmentID: "saved-z", Slot: 5, NetworkID: "shared", MAC: "02:00:00:00:00:05"},
		{AttachmentName: "m", AttachmentID: "saved-m", Slot: 2, NetworkID: "shared", MAC: "02:00:00:00:00:02"},
	}
	desired := []MachineNIC{{AttachmentName: "a", NetworkID: "shared"}, saved[0], saved[1]}
	desired[1].Slot, desired[2].Slot = 0, 1 // Freshly decoded map order is not placement.
	got, err := ReconcileNamedNICs("node", desired, saved)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].AttachmentName != "a" || got[0].Slot != 0 || got[0].AttachmentID != "named:a" || got[1] != saved[1] || got[2] != saved[0] {
		t.Fatalf("retained NIC identity changed: %+v", got)
	}
	updated, err := ReconcileNamedNICs("node", []MachineNIC{got[2], got[0]}, got)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated) != 2 || updated[0] != got[0] || updated[1] != saved[0] {
		t.Fatalf("removal renumbered NICs: %+v", updated)
	}
	// Network identity is independent of attachment identity, even though runtime
	// policy can separately reject applying a network change.
	changed := saved[0]
	changed.NetworkID = "other"
	updated, err = ReconcileNamedNICs("node", []MachineNIC{changed}, saved)
	if err != nil {
		t.Fatal(err)
	}
	if updated[0].AttachmentID != "saved-z" || updated[0].Slot != 5 {
		t.Fatalf("network change replaced identity: %+v", updated)
	}
}

func TestNamedNICNormalizationSeparatesAttachmentsOnOneNetwork(t *testing.T) {
	m := Machine{NICs: []MachineNIC{{AttachmentName: "left", NetworkID: "shared"}, {AttachmentName: "right", NetworkID: "shared"}}}
	NormalizeMachineNICs(&m)
	if m.NICs[0].AttachmentID != "named:left" || m.NICs[1].AttachmentID != "named:right" || m.NICs[0].Slot == m.NICs[1].Slot {
		t.Fatalf("network identity collapsed named NICs: %+v", m.NICs)
	}
	m.Runtime = &Runtime{NICs: []RuntimeNIC{{AttachmentID: m.NICs[1].AttachmentID, NetworkID: "shared", Slot: 1}, {AttachmentID: m.NICs[0].AttachmentID, NetworkID: "shared", Slot: 0}}}
	NormalizeMachineNICs(&m)
	if m.Runtime.NICs[0].DeviceID != "nic-device-1" || m.Runtime.NICs[1].DeviceID != "nic-device-0" {
		t.Fatalf("runtime identity collapsed: %+v", m.Runtime.NICs)
	}
}

func TestNamedVolumeSlotsSurviveReorderInsertionAndRemoval(t *testing.T) {
	two, five := 2, 5
	saved := []VolumeAttachment{{AttachmentName: "z", AttachmentSlot: &five, VolumeID: "z-volume"}, {AttachmentName: "m", AttachmentSlot: &two, VolumeID: "m-volume"}}
	desired := []VolumeAttachment{{AttachmentName: "a", VolumeID: "a-volume"}, {AttachmentName: "m", VolumeID: "m-volume"}, {AttachmentName: "z", VolumeID: "z-volume"}}
	got, err := ReconcileNamedVolumes("node", desired, saved)
	if err != nil {
		t.Fatal(err)
	}
	if *got[0].AttachmentSlot != 0 || *got[1].AttachmentSlot != 2 || *got[2].AttachmentSlot != 5 {
		t.Fatalf("disk slots changed: %+v", got)
	}
	updated, err := ReconcileNamedVolumes("node", []VolumeAttachment{got[2], got[0]}, got)
	if err != nil {
		t.Fatal(err)
	}
	if *updated[0].AttachmentSlot != 5 || *updated[1].AttachmentSlot != 0 {
		t.Fatalf("removal renumbered disks: %+v", updated)
	}
	if !reflect.DeepEqual(saved[0], VolumeAttachment{AttachmentName: "z", AttachmentSlot: &five, VolumeID: "z-volume"}) {
		t.Fatal("mutated saved disk")
	}
}

func TestNamedAttachmentIdentityRejectsAmbiguity(t *testing.T) {
	_, err := ReconcileNamedNICs("node", []MachineNIC{{AttachmentName: "same"}, {AttachmentName: "same"}}, nil)
	if err == nil {
		t.Fatal("duplicate NIC name accepted")
	}
	_, err = ReconcileNamedVolumes("node", []VolumeAttachment{{AttachmentName: "same"}, {AttachmentName: "same"}}, nil)
	if err == nil {
		t.Fatal("duplicate disk name accepted")
	}

}

func TestNamedAttachmentDiagnosticPreservesOwnerAndCondition(t *testing.T) {
	_, err := ReconcileNamedNICs("node", []MachineNIC{{AttachmentName: "same"}, {AttachmentName: "same"}}, nil)
	var detail *diagnostic.Error
	if !errors.As(err, &detail) || detail.Code != diagnostic.CodeConflict {
		t.Fatalf("error = %v; want structured conflict", err)
	}
	want := "attachment identity cannot be resolved\n  machine: node\n  attachment kind: NIC\n  attachment: named:same\n  problem: requested identity is empty or duplicated"
	if err.Error() != want {
		t.Fatalf("diagnostic = %q; want %q", err, want)
	}
}

func TestNamedNICRejectsInvalidSavedIdentity(t *testing.T) {
	for _, nic := range []MachineNIC{
		{AttachmentName: "left", Slot: 0},
		{AttachmentName: "left", AttachmentID: "named:left", NativeDevice: "uplink", Slot: -1},
	} {
		if _, err := ReconcileNamedNICs("node", []MachineNIC{nic}, []MachineNIC{nic}); err == nil {
			t.Fatalf("invalid saved NIC accepted: %+v", nic)
		}
	}
}

func TestNamedNICSlotsRetainPositionsBeyondFormerQuotas(t *testing.T) {
	saved := []MachineNIC{{AttachmentName: "native", AttachmentID: "named:native", NativeDevice: "uplink", Slot: 150}}
	got, err := ReconcileNamedNICs("node", []MachineNIC{saved[0], {AttachmentName: "new", NativeDevice: "new-uplink"}}, saved)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Slot != 0 || got[1].Slot != 150 {
		t.Fatalf("slots changed: %+v", got)
	}
}
