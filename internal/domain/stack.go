// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "time"

// StackRegistration records the last manifest accepted for a named stack and
// the dependency order needed to tear it down without reopening that manifest.
type StackRegistration struct {
	SSHKeyID     string    `json:"ssh_key_id,omitempty"`
	Name         string    `json:"name"`
	Source       string    `json:"source,omitempty"`
	SourceDigest string    `json:"source_digest,omitempty"`
	MachineOrder []string  `json:"machine_order,omitempty"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}
