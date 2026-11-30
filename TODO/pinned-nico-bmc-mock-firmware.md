<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Pinned NICo bmc-mock DPU firmware reporting

Status: in progress

Priority: HIGH

## Motivation

The NICo VM lab uses the public NVIDIA `bmc-mock` service for Redfish identity,
topology, authentication, credential rotation, firmware inventory, and power.
Its generated-machine command line creates every DPU with
`DpuSettings::default()`, so all four existing DPU firmware fields are empty.
NICo consequently stops in
`DPUInitializing/WaitingForPlatformConfiguration` with:

```text
Bmc FW not yet at the expected version. Expected: BF-25.10-20, Current: ""
```

Replacing the mature simulator would recreate a much larger Redfish surface.
The selected approach retains that implementation and the working
libvirt-to-vmd power path while keeping the exact upstream source pin and a
small readable downstream patch in `library/bmc`.

## Dependencies and overlap

- The durable reusable image library contract owns BMC image publication.
  This plan owns the pinned `bmc-mock` source, downstream firmware patch, its
  configuration contract, and the remaining clean NICo-local firmware
  acceptance workflow.
- The existing `vm-bmc-virsh` shim and vmd AF_VSOCK authorization remain the
  target power boundary and are unchanged by this work.
- The NICo host lifecycle adapter plan is independent; it does not own Redfish
  firmware reporting.
- NICo-local remains an example and does not become a core vm release gate.

## Scope

- Pin the full commit SHA of the public `NVIDIA/infra-controller` workspace
  containing `bmc-mock`, plus the SHA-256 digest of its immutable source
  archive.
- Keep the complete downstream source change as a readable patch under
  `library/bmc/bmc-mock` and link directly to the exact public upstream tree.
- Download only the pinned archive, verify its digest, apply the patch with
  fuzz disabled, and build the OCI image from that exact source.
- Derive the default example tag from the pinned commit and an explicit
  downstream patch revision so an old generic tag cannot satisfy the registry
  probe after either input changes.
- Add generated-machine CLI options for the DPU BMC, UEFI, CEC, and NIC
  firmware versions. Thread them through the existing `DpuFirmwareVersions`
  and `DpuSettings` types into the Redfish inventory.
- Make all four values required image-owned runtime configuration. Give the
  NICo-local BMC child image the current BF3 catalog defaults:
  `BF-25.10-20`, `4.13.2-12-g943a91640d`,
  `00.02.0195.0000_n02`, and `32.47.2682`.
- Pass the same tuple to host-BMC and DPU-BMC endpoints for an instance so both
  generated views describe the same DPU.
- Add a regression test in the patch that constructs the generated Redfish
  state and verifies all four firmware inventory IDs and versions.
- Update the reusable BMC acceptance fixture for the extended production
  launcher contract, then run focused and NICo-local acceptance.

## Non-goals

- Reimplementing `bmc-mock`, Redfish, authentication, credential rotation,
  identity generation, topology, firmware update behavior, or power control.
- Vendoring the entire `infra-controller` workspace into this repository.
- Patching NICo, relaxing its firmware policy, or treating empty firmware as
  valid.
- Changing a vm command, stack YAML field, persisted-state schema, or vmd power
  authorization rule.
- Claiming physical BlueField or production BMC fidelity from the VM lab.
- Automatically following upstream `main` or accepting a patch with fuzz when
  the pinned source no longer matches.

## Proposed CLI and data model

No vm CLI, stack schema, or persisted-state change is proposed. The downstream
`bmc-mock` command line adds:

```text
--dpu-bmc-firmware VERSION
--dpu-uefi-firmware VERSION
--dpu-cec-firmware VERSION
--dpu-nic-firmware VERSION
```

The reusable guest launcher reads these required values from
`/etc/vm/environment`:

```text
BMC_DPU_BMC_FIRMWARE
BMC_DPU_UEFI_FIRMWARE
BMC_DPU_CEC_FIRMWARE
BMC_DPU_NIC_FIRMWARE
```

The source ownership boundary is:

```text
library/bmc/bmc-mock/
├── README.md
├── build.sh
├── configurable-dpu-firmware.patch
└── source.env
```

`source.env` contains an unconditional full commit, archive URL, and digest;
ambient environment variables cannot select a different revision. The build
extracts into a temporary directory, verifies the digest before extraction,
requires the expected Dockerfile, and applies the patch with `--fuzz=0`.

Firmware strings are explicit product versions, not the OCI tag, simulator
binary version, or `DPU_SYS_IMAGE` identity. First boot accepts only the same
bounded character set already safe for `/etc/vm/environment`; empty values are
terminal before the container starts.

## Implementation phases

1. Add the source manifest, readable patch, integrity-checked library build
   entry point, and exact-source documentation.
2. Pass the four firmware values through the reusable launcher and NICo-local
   BMC defaults without changing the stack schema. Make the existing example
   wrapper build the pinned source instead of an arbitrary checkout.
3. Add the patched Rust inventory regression and update the library-owned
   Redfish power fixture for the new launcher arguments.
4. Verify patch application against the exact archive, run the focused Rust,
   Go, shell, and library checks, then run the repository-built vm CLI for a
   clean NICo-local acceptance.
5. Confirm every DPU passes the former firmware gate. Transfer the lasting pin,
   configuration, and fidelity contracts to durable documentation, then remove
   this completed TODO and its roadmap row.

## Verification strategy

- Verify the downloaded archive against the checked-in SHA-256 digest and
  apply the checked-in patch to it with zero fuzz.
- Run `cargo test -p bmc-mock --bin bmc-mock
  reports_configured_dpu_firmware_versions` in the patched pinned workspace.
  The test checks `BMC_Firmware`, `DPU_UEFI`, `Bluefield_FW_ERoT`, and `DPU_NIC`
  in the state served by the generated Redfish router.
- Run the package-local Go tests for the Redfish power fixture and shell syntax
  checks for every changed launcher/build script.
- Run `just test-library bmc/redfish-power` through the repository's library
  workflow to preserve authenticated reset behavior across the extended
  command line.
- Build and operate the NICo-local images and VMs only through the
  repository-built `build/bin/vm` workflow with `--state-dir .state`.
- In the full lab, query each DPU BMC's firmware inventory and confirm NICo
  advances beyond the former platform-configuration wait.

## Acceptance criteria

- The OCI build is reproducible from the checked-in full commit, archive
  digest, and patch without using an arbitrary local `infra-controller`
  checkout.
- A reader can inspect the exact upstream source and every downstream line from
  files and immutable links under `library/bmc/bmc-mock`.
- A source/archive mismatch or patch drift fails before the OCI build.
- Both BMC roles receive all four configured versions, and the generated
  Redfish inventory reports them under the IDs NICo consumes.
- Changing the four image defaults requires no Rust source or patch edit.
- The regression fails against the unpatched pinned source and passes after the
  patch.
- Existing authenticated Redfish power operations still reach only the
  stack-bound peer through the current shim and vmd protocol.
- Every NICo-local DPU reports `BMC_Firmware.Version == "BF-25.10-20"` and
  advances beyond the previously observed firmware-policy wait.
- Durable docs identify the exact source/patched boundary and do not describe
  `bmc-mock` as unmodified.

## Risks

- Upstream source layout or generated-machine logic may change at the next
  intentional pin update, requiring a deliberate patch rebase.
- The selected firmware tuple follows the current BF3 catalog and will need an
  image-default update when the paired NICo policy changes.
- A full workspace Rust build is larger than this patch; external registry,
  toolchain, or network failures must be distinguished from patch failures.
- Passing the firmware gate may expose a later, unrelated hardware-simulation
  gap in the NICo lifecycle.
- The public archive is immutable by commit but its delivery remains an
  external build dependency; the digest prevents silent substitution, not
  unavailability.

## Unresolved decisions

- Decide after clean NICo-local acceptance whether to submit the four CLI
  options upstream or retain the downstream patch indefinitely.
- Define the evidence required to move to a newer `infra-controller` commit:
  at minimum digest verification, zero-fuzz patch application or reviewable
  rebase, the focused regression, library power acceptance, and NICo-local
  firmware-gate acceptance.
- If NICo advances to another lifecycle blocker, decide whether that behavior
  is already supported by the pinned serious mock or needs a separately scoped
  downstream change.
