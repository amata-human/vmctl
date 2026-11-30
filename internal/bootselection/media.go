// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package bootselection validates runtime boot intent independently of device
// enumeration and the persistent machine specification.
package bootselection

import (
	"reflect"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func ValidateMedia(machine domain.Machine, selection domain.MediaBootSelection) error {
	if err := ValidateMediaSelection(selection); err != nil {
		return err
	}
	for _, attached := range machine.Volumes {
		if attached.VolumeID != selection.MediaID {
			continue
		}
		if attached.Type != domain.VolumeTypeMedia || !attached.ReadOnly ||
			attached.OwnerBMCID != selection.BMCID || attached.OwnerTargetID != machine.ID ||
			attached.ContentSHA256 != selection.SHA256 || !reflect.DeepEqual(attached.OwnerDevice, selection.OwnerDevice) || (selection.SizeBytes != 0 && attached.SizeBytes != selection.SizeBytes) {
			return &diagnostic.Error{Code: diagnostic.CodeConflict,
				Summary: "selected boot media identity or ownership changed",
				Fields:  []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "media ID", Value: selection.MediaID}},
				Hint:    "clear the pending boot selection, then select the intended inserted media again"}
		}
		return nil
	}
	return &diagnostic.Error{Code: diagnostic.CodeConflict,
		Summary: "selected boot media is no longer inserted",
		Fields:  []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "media ID", Value: selection.MediaID}},
		Hint:    "insert the selected media again or clear the pending boot selection"}
}
