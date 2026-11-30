// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

// StatusPort exposes a temporary lab replacement for the missing RShim/firmware status channel.
// This endpoint carries no provisioning configuration or credentials.
const StatusPort = "18580"
const StatusPath = "/installation-status"

type Status struct {
	RequestID string `json:"request_id"`
	Phase     string `json:"phase"`
	Error     string `json:"error,omitempty"`
}

func (s Status) Validate() error {
	if s.RequestID != "" || s.Phase != "waiting" {
		if err := validateID(s.RequestID); err != nil {
			return err
		}
	}
	switch s.Phase {
	case "waiting", "installing", "rebooting", "booted":
		if s.Error != "" {
			return invalid("nonfailed installer status contains an error")
		}
	case "failed":
		if s.Error == "" {
			return invalid("failed installer status has no error")
		}
	default:
		return invalid("unknown installer status phase")
	}
	return nil
}
