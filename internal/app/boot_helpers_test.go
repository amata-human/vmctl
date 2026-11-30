// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package app

import "github.com/NVIDIA/vmctl/internal/domain"

func testPendingNetwork(machine domain.Machine) bool {
	return machine.BootSetting != nil && machine.BootSetting.Option.Source == domain.BootNetwork
}
