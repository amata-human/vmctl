// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package action marks individual durable and external mutation boundaries.
// Production builds execute effects directly. Recovery-test builds may attach
// a controller that observes and interrupts them. Descriptions are static,
// human-readable effect summaries; they must not contain resource identifiers,
// paths, command arguments, credentials, or other runtime values.
package action

import (
	"errors"
	"strings"
)

var ErrDescriptionRequired = errors.New("action description is required")

func validateDescription(description string) error {
	if strings.TrimSpace(description) == "" {
		return ErrDescriptionRequired
	}
	return nil
}
