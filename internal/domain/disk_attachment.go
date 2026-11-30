// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "github.com/NVIDIA/vmctl/internal/diagnostic"

// DiskAttachment describes how a machine presents its primary disk. The backing
// image and its content do not own the controller selection.
type DiskAttachment struct {
	Controller string `json:"controller,omitempty"`
}

const DefaultDiskController = "virtio-blk-pci"

// EffectiveDiskController preserves the frontend of registrations predating this field.
func EffectiveDiskController(model string) string {
	if model == "" {
		return DefaultDiskController
	}
	return model
}

func ValidateDiskController(machine, attachment, model string) error {
	switch EffectiveDiskController(model) {
	case DefaultDiskController, "nvme":
		return nil
	default:
		return &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "disk attachment controller is not supported",
			Fields: []diagnostic.Field{
				{Label: "machine", Value: machine},
				{Label: "attachment", Value: attachment},
				{Label: "received controller", Value: model},
				{Label: "supported controllers", Value: "virtio-blk-pci, nvme"},
			},
		}
	}
}

// ValidateDiskAttachments checks controller intent before storage preparation.
func (machine Machine) ValidateDiskAttachments() error {
	if err := ValidateDiskController(machine.Name, "primary disk", machine.PrimaryDisk.Controller); err != nil {
		return err
	}
	for _, attachment := range machine.Volumes {
		name := attachment.Name
		if name == "" {
			name = attachment.VolumeID
		}
		if err := ValidateDiskController(machine.Name, name, attachment.Controller); err != nil {
			return err
		}
	}
	return nil
}
