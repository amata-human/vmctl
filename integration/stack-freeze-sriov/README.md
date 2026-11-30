<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->
# Native SR-IOV checkpoint acceptance

Run in the disposable nested KVM development VM described by the repository's
`deploy-vmctl-vm` skill. Install the Core under test into that VM's command PATH,
select its state with `VM_STATE_DIR`, and import `library/ubuntu-26.04-amd64:latest`.
The guest needs the stock Linux `pci-pf-stub` module and Python 3.

```sh
VM_CHECKPOINT_TEST_OUTPUT=/private/new-evidence-directory \
  bash integration/stack-freeze-sriov/test.sh
```

This fixture builds an original MIT native device with one PF and two VFs.
Linux's generic PF stub enables and discovers both VFs. The guest writes a
different native register value into each function, captures the stack,
removes its original machine/device storage, and restores it. Acceptance checks
all function values, enabled VF topology, the guest boot ID and a RAM marker.
The test always tears down its stack; the private evidence directory retains
the snapshot for inspection and must be removed by the caller afterward.

The shared native frontend must load PF state before child VF state, create
restored VFs frozen through `VMDeviceOpenVFFrozen`, and resume the complete
family after all payloads load. The dedicated fixture isolates those lifecycle
requirements from vendor firmware initialization. BF4 model/policy and tenant
SF/HWS forwarding are covered by library checkpoint regressions; this fixture
alone does not qualify a complete Nico deployment.
