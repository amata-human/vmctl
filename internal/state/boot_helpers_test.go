// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package state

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

const legacyMachineColumnsV48 = `id, name, image, backing_image_id, backing_image_hash, disk_path, arch, machine_type,
cpu_model, smbios_manufacturer, smbios_product, smbios_serial, nic_model, firmware, cpus, memory_mib, allow_egress, boot_once_network,
pending_boot_once_network, vsock_cid, ssh_user, state, created_at, stack,
config_drive_path, max_nic_slots`
