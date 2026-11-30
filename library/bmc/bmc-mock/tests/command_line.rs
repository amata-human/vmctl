// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

#[cfg(test)]
mod vm_patch_audit {
    use super::*;
    #[test]
    fn upstream_state_file_accepts_existing_account_path() {
        let args = Args::try_parse_from([
            "bmc-mock",
            "--libvirt-domain",
            "power-target",
            "--state-file",
            "/var/lib/vm-bmc-mock/accounts.json",
        ])
        .unwrap();
        args.validate().unwrap();
        let AppType::LibvirtApp { libvirt, .. } = args.app_type() else {
            panic!("libvirt expected");
        };
        assert_eq!(
            libvirt.state_file.unwrap(),
            std::path::PathBuf::from("/var/lib/vm-bmc-mock/accounts.json")
        );
    }

    #[test]
    fn dpu_exposes_config_media() {
        let args = Args::try_parse_from([
            "bmc-mock",
            "--machine-role",
            "dpu",
            "--libvirt-domain",
            "target",
        ])
        .unwrap();
        let AppType::LibvirtApp { machine, .. } = args.app_type() else {
            panic!("libvirt expected");
        };
        let devices = machine
            .libvirt_virtual_media_devices()
            .expect("DPU must expose configuration media");
        assert_eq!(devices.len(), 1);
        assert_eq!(devices[0].id, "ConfigCd");
    }
    #[test]
    fn configurable_firmware_reaches_host_and_dpu_inventory() {
        for role in ["host", "dpu"] {
            let args = Args::try_parse_from([
                "bmc-mock",
                "--machine-role",
                role,
                "--hardware-profile",
                "hpe_proliant_dl380a_gen11",
                "--dpu-count",
                "1",
                "--dpu-bmc-firmware",
                "test-bmc",
                "--dpu-uefi-firmware",
                "test-uefi",
                "--dpu-bsp-firmware",
                "test-bsp",
                "--dpu-cec-firmware",
                "test-cec",
                "--dpu-nic-firmware",
                "test-nic",
            ])
            .unwrap();
            let AppType::JustMockApp { machine, .. } = args.app_type() else {
                panic!("mock expected")
            };
            let (_, state) = bmc_mock::machine_router(
                &machine.machine_info(),
                std::sync::Arc::new(bmc_mock::test_support::TestCallbacks::default()),
                String::new(),
                false,
                bmc_mock::MachineRouterOptions::default(),
            );
            for (id, expected) in [
                ("BMC_Firmware", "test-bmc"),
                ("DPU_UEFI", "test-uefi"),
                ("DPU_BSP", "test-bsp"),
                ("Bluefield_FW_ERoT", "test-cec"),
                ("DPU_NIC", "test-nic"),
            ] {
                let inventory = state
                    .update_service_state
                    .find_firmware_inventory(id)
                    .unwrap();
                assert_eq!(inventory["Version"], expected, "{role} {id}");
            }
        }
    }
}
