// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package lifecycle

import "github.com/NVIDIA/vmctl/internal/domain"

func testNetworkSetting(enabled bool) *domain.BootSetting {
	if !enabled {
		return nil
	}
	return &domain.BootSetting{ID: "test-selection", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}
}
func testPendingNetwork(machine domain.Machine) bool {
	return machine.BootSetting != nil && machine.BootSetting.Option.Source == domain.BootNetwork
}
