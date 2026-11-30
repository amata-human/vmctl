// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"slices"
	"sort"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// NamedNICAttachmentID separates a named attachment from legacy network-based
// identity. The name is scoped to its owning machine, never to its network.
func NamedNICAttachmentID(name string) string { return "named:" + name }

func attachmentIdentityError(machine, kind, name, problem string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "attachment identity cannot be resolved",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine}, {Label: "attachment kind", Value: kind},
			{Label: "attachment", Value: name}, {Label: "problem", Value: problem}}}
}

func nicIdentity(nic MachineNIC) string {
	if nic.AttachmentName != "" {
		return NamedNICAttachmentID(nic.AttachmentName)
	}
	if nic.AttachmentID != "" {
		return nic.AttachmentID
	}
	if nic.NetworkID != "" {
		return nic.NetworkID
	}
	return nic.NetworkName
}

// ReconcileNamedNICs preserves retained identities and slots before allocating
// additions. It does not decide whether a settings change can be applied live.
func ReconcileNamedNICs(machine string, desired, saved []MachineNIC) ([]MachineNIC, error) {
	result := slices.Clone(desired)
	previous := make(map[string]MachineNIC, len(saved))
	for _, nic := range saved {
		key := nicIdentity(nic)
		if _, exists := previous[key]; exists {
			return nil, attachmentIdentityError(machine, "NIC", key, "saved identity is duplicated")
		}
		previous[key] = nic
	}
	used := make(map[int]bool)
	seen := make(map[string]bool)
	var additions []int
	for i := range result {
		nic := &result[i]
		key := nicIdentity(*nic)
		if key == "" || seen[key] {
			return nil, attachmentIdentityError(machine, "NIC", key, "requested identity is empty or duplicated")
		}
		seen[key] = true
		if current, exists := previous[key]; exists {
			if current.AttachmentID == "" {
				return nil, attachmentIdentityError(machine, "NIC", key, "saved attachment ID is missing")
			}
			if current.Slot < 0 || used[current.Slot] {
				return nil, attachmentIdentityError(machine, "NIC", key, "saved slot is invalid or duplicated")
			}
			nic.AttachmentID, nic.Slot = current.AttachmentID, current.Slot
			used[nic.Slot] = true
		} else {
			additions = append(additions, i)
		}
	}
	sort.Slice(additions, func(i, j int) bool { return nicIdentity(result[additions[i]]) < nicIdentity(result[additions[j]]) })
	for _, i := range additions {
		nic := &result[i]
		slot := 0
		for used[slot] {
			slot++
		}
		nic.AttachmentID, nic.Slot = nicIdentity(*nic), slot
		used[slot] = true
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Slot < result[j].Slot })
	return result, nil
}

// ReconcileNamedVolumes assigns persistent logical slots. These stabilize
// attachment and QEMU object identity; the machine's persisted PCI layout
// determines guest PCI allocation independently.
func ReconcileNamedVolumes(machine string, desired, saved []VolumeAttachment) ([]VolumeAttachment, error) {
	result := slices.Clone(desired)
	previous := make(map[string]VolumeAttachment)
	for _, volume := range saved {
		if volume.AttachmentName == "" {
			continue
		}
		if _, exists := previous[volume.AttachmentName]; exists {
			return nil, attachmentIdentityError(machine, "disk", volume.AttachmentName, "saved identity is duplicated")
		}
		previous[volume.AttachmentName] = volume
	}
	used := make(map[int]bool)
	seen := make(map[string]bool)
	var additions []int
	for i := range result {
		volume := &result[i]
		if volume.AttachmentName == "" {
			continue
		}
		if seen[volume.AttachmentName] {
			return nil, attachmentIdentityError(machine, "disk", volume.AttachmentName, "requested identity is duplicated")
		}
		seen[volume.AttachmentName] = true
		if current, exists := previous[volume.AttachmentName]; exists {
			if current.AttachmentSlot == nil || *current.AttachmentSlot < 0 || used[*current.AttachmentSlot] {
				return nil, attachmentIdentityError(machine, "disk", volume.AttachmentName, "saved slot is missing, invalid, or duplicated")
			}
			slot := *current.AttachmentSlot
			volume.AttachmentSlot = &slot
			used[slot] = true
		} else {
			additions = append(additions, i)
		}
	}
	sort.Slice(additions, func(i, j int) bool { return result[additions[i]].AttachmentName < result[additions[j]].AttachmentName })
	for _, i := range additions {
		slot := 0
		for used[slot] {
			slot++
		}
		result[i].AttachmentSlot = &slot
		used[slot] = true
	}
	return result, nil
}
