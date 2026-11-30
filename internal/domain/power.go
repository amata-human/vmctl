// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "time"

// PowerBinding authorizes one BMC machine to control one target machine.
// Both identities are immutable machine UUIDs; guest requests never carry the
// target identity.
type PowerBinding struct {
	BMCMachineID    string    `json:"bmc_machine_id"`
	TargetMachineID string    `json:"target_machine_id"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}
