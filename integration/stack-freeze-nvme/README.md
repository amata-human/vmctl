<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# NVMe running-state checkpoint

Run inside the disposable nested-KVM host from Core's deploy-vmctl-vm skill.
Put the checkout-built `vm` in PATH, set its explicit VM_STATE_DIR, and import
library/ubuntu-26.04-amd64:latest through the supported image export/import CLI.
One inner VM uses two CPUs and 2 GiB RAM; reserve the skill's outer-host margin.
The local driverless PCI fixture selects the managed native QEMU runtime,
matching Spark4's launch path. It needs no external device source or guest driver.

```sh
VM_CHECKPOINT_TEST_OUTPUT=/private/new-nvme-evidence bash test.sh
```

The guest boots from an NVMe root disk and keeps two concurrent writers running.
Every write is synchronized and read back. Source resume and full restore must
preserve the boot ID, worker PID/start time, volatile nonce and RAM marker while
both writers make new progress after each check starts. A separate immutable,
fsynced sentinel is verified with direct I/O after restore so restored page cache
cannot hide missing or changed captured disk contents. The captured disk is restored together
with controller queues and execution state.

Against the previous QEMU 10.2.4 managed runtime, set
VM_CHECKPOINT_EXPECT_REJECTION=1 to reproduce its explicit non-migratable NVMe
controller failure. The ordinary acceptance run fails on that runtime.

The fixture removes its VM on exit. The caller owns its evidence directory,
including the private RAM/disk snapshot, and must remove it after validation.
