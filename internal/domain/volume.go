// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type VolumeType string

const (
	VolumeTypeData  VolumeType = "data"
	VolumeTypeMedia VolumeType = "media"
)

type VolumePhase string

const (
	VolumeCreating VolumePhase = "creating"
	VolumeReady    VolumePhase = "ready"
	VolumeDeleting VolumePhase = "deleting"
)

// Volume is a durable, unformatted raw block image. Stack ownership controls
// lifecycle only; partitioning, formatting, and mounting belong to the guest.
type Volume struct {
	ID                  string            `json:"id"`
	Name                string            `json:"name"`
	Type                VolumeType        `json:"type"`
	Path                string            `json:"path"`
	SizeBytes           int64             `json:"size_bytes"`
	Phase               VolumePhase       `json:"phase"`
	Stack               string            `json:"stack,omitempty"`
	ContentSHA256       string            `json:"content_sha256,omitempty"`
	OwnerBMCMachineID   string            `json:"owner_bmc_machine_id,omitempty"`
	OwnerBMCMachineName string            `json:"owner_bmc_machine_name,omitempty"`
	OwnerTargetID       string            `json:"owner_target_machine_id,omitempty"`
	OwnerTargetName     string            `json:"owner_target_machine_name,omitempty"`
	OwnerDevice         *DeviceMediaOwner `json:"owner_device,omitempty"`
	AttachedMachineID   string            `json:"attached_machine_id,omitempty"`
	AttachedMachineName string            `json:"attached_machine_name,omitempty"`
	CreatedAt           time.Time         `json:"created_at"`
}

// DeviceMediaOwner scopes a media volume to one device attachment and activation.
// BMC ownership and device ownership are mutually exclusive.
type DeviceMediaOwner struct {
	DeviceID  string `json:"device_id"`
	Port      string `json:"port"`
	BindingID string `json:"binding_id"`
	Epoch     string `json:"epoch"`
}

// ValidateMediaOwnership requires one complete owner for media and none for data.
func (v Volume) ValidateMediaOwnership() error {
	if v.Type == VolumeTypeData {
		if v.ContentSHA256 != "" || v.OwnerBMCMachineID != "" || v.OwnerTargetID != "" || v.OwnerDevice != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "data volume cannot have virtual media ownership"}
		}
		return nil
	}
	complete := v.ContentSHA256 != "" && v.OwnerTargetID != ""
	if owner := v.OwnerDevice; owner != nil {
		complete = complete && v.OwnerBMCMachineID == "" && owner.DeviceID != "" && owner.Port != "" && owner.BindingID != "" && owner.Epoch != ""
	} else {
		complete = complete && v.OwnerBMCMachineID != ""
	}
	if !complete {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "virtual media ownership is incomplete"}
	}
	return nil
}

// BootSelection snapshots immutable content and exactly one media owner.
func (v Volume) BootSelection() MediaBootSelection {
	m := MediaBootSelection{MediaID: v.ID, SHA256: v.ContentSHA256, BMCID: v.OwnerBMCMachineID, SizeBytes: v.SizeBytes}
	if v.OwnerDevice != nil {
		owner := *v.OwnerDevice
		m.OwnerDevice = &owner
	}
	return m
}

// BootAttachment is the read-only runtime view of a managed media volume.
func (v Volume) BootAttachment() VolumeAttachment {
	return VolumeAttachment{VolumeID: v.ID, Name: v.Name, Type: v.Type, Path: v.Path, ReadOnly: true,
		OwnerBMCID: v.OwnerBMCMachineID, OwnerTargetID: v.OwnerTargetID, OwnerDevice: v.BootSelection().OwnerDevice,
		ContentSHA256: v.ContentSHA256, SizeBytes: v.SizeBytes}
}

// VolumeAttachment records one machine's durable block-device intent.
type VolumeAttachment struct {
	// AttachmentSlot stabilizes named disk object identity independently of the
	// machine's persisted PCI layout.
	AttachmentName string            `json:"attachment_name,omitempty"`
	AttachmentSlot *int              `json:"attachment_slot,omitempty"`
	Controller     string            `json:"controller,omitempty"`
	OwnerDevice    *DeviceMediaOwner `json:"owner_device,omitempty"`
	SizeBytes      int64             `json:"size_bytes,omitempty"`
	VolumeID       string            `json:"volume_id"`
	Name           string            `json:"name"`
	Type           VolumeType        `json:"type"`
	Path           string            `json:"path"`
	ReadOnly       bool              `json:"read_only,omitempty"`
	OwnerBMCID     string            `json:"owner_bmc_machine_id,omitempty"`
	OwnerTargetID  string            `json:"owner_target_machine_id,omitempty"`
	ContentSHA256  string            `json:"content_sha256,omitempty"`
	// MediaSlot is the target-scoped position of an inserted BMC medium. Each
	// inserted medium holds a distinct slot, which selects its guest serial.
	MediaSlot int `json:"media_slot,omitempty"`
}

// VolumeSerial returns the stable 20-byte virtio-blk serial derived from a
// volume UUID. Linux exposes it beneath /dev/disk/by-id/virtio-<serial>.
func VolumeSerial(id string) string {
	serial := strings.ReplaceAll(strings.ToLower(id), "-", "")
	if len(serial) > 20 {
		serial = serial[:20]
	}
	return serial
}

// MediaVolumeSerial is stable across media replacement for one slot of a
// BMC/target relationship, so a guest can use one device identity for each
// virtual-media slot without learning host paths or individual volume UUIDs.
// Slot 0 keeps the serial of the former single-medium layout.
func MediaVolumeSerial(bmcMachineID, targetMachineID string, slot int) string {
	identity := bmcMachineID + "\x00" + targetMachineID
	if slot != 0 {
		identity += "\x00" + strconv.Itoa(slot)
	}
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])[:20]
}
