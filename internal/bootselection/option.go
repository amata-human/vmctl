// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package bootselection

import (
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

// ValidateOption validates the public option independently of runtime state.
func ValidateOption(option domain.BootOption) error {
	switch option.Source {
	case domain.BootDisk, domain.BootNetwork:
		if option.Media == nil {
			return nil
		}
	case domain.BootMedia:
		if option.Media != nil {
			return ValidateMediaSelection(*option.Media)
		}
	}
	return invalidOption()
}

func invalidOption() error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "boot option is invalid", Hint: "select disk, network, or an owned media attachment with its immutable content identity"}
}

func ValidateSetting(setting domain.BootSetting) error {
	if setting.ID == "" || setting.Lifetime != domain.BootOnce && setting.Lifetime != domain.BootPersistent {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "boot setting identity or lifetime is invalid", Hint: "provide a selection identity and a once or persistent lifetime"}
	}
	if setting.Option.Media != nil && setting.Option.Media.OwnerDevice != nil && setting.Lifetime != domain.BootOnce {
		return invalidOption()
	}
	return ValidateOption(setting.Option)
}

// Reserve snapshots both the default order and any overriding BMC selection.
// Omission retains the legacy disk policy. A completed one-time selection does
// not consume the machine default.
func Reserve(machine domain.Machine, intentID string) domain.BootIntent {
	intent := domain.BootIntent{ID: intentID, Option: domain.BootOption{Source: domain.BootDisk}, Lifetime: domain.BootPersistent}
	intent.DefaultBootOrder = append([]string(nil), machine.BootOrder...)
	if len(intent.DefaultBootOrder) != 0 {
		intent.Option.Source = intent.DefaultBootOrder[0]
	}
	if machine.BootSetting != nil {
		intent.SettingID = machine.BootSetting.ID
		intent.Option = machine.BootSetting.Option
		intent.Lifetime = machine.BootSetting.Lifetime
		if intent.Option.Media != nil {
			media := *intent.Option.Media
			if media.OwnerDevice != nil {
				owner := *media.OwnerDevice
				media.OwnerDevice = &owner
			}
			intent.Option.Media = &media
		}
	}
	return intent
}

// Complete must run inside the same transaction as the runtime running commit.
func Complete(machine *domain.Machine, intentID string) error {
	if machine.BootIntent == nil || machine.BootIntent.ID != intentID {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "accepted boot intent changed before completion"}
	}
	if machine.BootIntent.Lifetime == domain.BootOnce && machine.BootSetting != nil && machine.BootSetting.ID == machine.BootIntent.SettingID {
		machine.BootSetting = nil
	}
	machine.BootIntent = nil
	return nil
}

// ValidateMediaSelection requires an immutable identity and exactly one owner.
func ValidateMediaSelection(m domain.MediaBootSelection) error {
	if m.MediaID == "" || m.MediaID == "." || m.MediaID == ".." || filepath.Base(m.MediaID) != m.MediaID || strings.ContainsAny(m.MediaID, "\\\x00") || len(m.SHA256) != 64 || m.SizeBytes < 0 {
		return invalidOption()
	}
	if owner := m.OwnerDevice; owner != nil {
		if m.BMCID != "" || owner.DeviceID == "" || owner.Port == "" || owner.BindingID == "" || owner.Epoch == "" || m.SizeBytes <= 0 || m.SizeBytes > 4<<30 {
			return invalidOption()
		}
	} else if m.BMCID == "" {
		return invalidOption()
	}
	for _, c := range m.SHA256 {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return invalidOption()
		}
	}
	return nil
}
