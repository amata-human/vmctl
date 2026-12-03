// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "github.com/NVIDIA/vmctl/internal/acceleration"

// BootOption selects a device, not the protocol used by firmware on that device.
// Network preserves firmware-controlled discovery (including PXE and HTTP).
type BootOption struct {
	Source string              `json:"source"`
	Media  *MediaBootSelection `json:"media,omitempty"`
}

const (
	BootDisk       = "disk"
	BootNetwork    = "network"
	BootMedia      = "media"
	BootOnce       = "once"
	BootPersistent = "persistent"
)

// BootSetting is independent of an already accepted reservation. ID prevents
// completion of an older selection from consuming a newer, identical selection.
type BootSetting struct {
	ID       string     `json:"id"`
	Lifetime string     `json:"lifetime"`
	Option   BootOption `json:"option"`
}

// BootIntent exists only until execution has been observed and committed, or
// an explicit stop/delete/supersession cancels it. Request deadlines do not own it.
type BootIntent struct {
	DefaultBootOrder   []string            `json:"default_boot_order,omitempty"`
	RestoreExecution   string              `json:"restore_execution,omitempty"`
	LeavePaused        bool                `json:"leave_paused,omitempty"`
	ID                 string              `json:"id"`
	PowerOperationID   string              `json:"power_operation_id,omitempty"`
	OriginalGeneration string              `json:"original_generation,omitempty"`
	SettingID          string              `json:"setting_id,omitempty"`
	Lifetime           string              `json:"lifetime"`
	Option             BootOption          `json:"option"`
	Force              bool                `json:"force"`
	Accelerator        acceleration.Policy `json:"accelerator"`
	Obstruction        string              `json:"obstruction,omitempty"`
}
