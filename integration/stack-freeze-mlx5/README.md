<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# mlx5 stack checkpoint acceptance

Run in the disposable development VM from the repository's deploy-vmctl-vm
skill, using the checkout client and its managed native QEMU frontend. This
fixture needs the mlx5 library's `cmd/mlx5-checkpoint` entrypoint and the
checkpoint-enabled SDK. The image catalog must contain
`library/ubuntu-26.04-amd64`.

Copy the files in this directory and the scripts in `../stack-freeze/` to
`$HOME/freeze-test`. Place the device library under `$HOME/src/library`, or
adjust the three `build` paths in `cluster.yaml`. Export `VM_BIN` pointing at
the client under test and `VM_STATE` pointing at an isolated state directory.

```sh
export FREEZE_NIC_DRIVER=mlx5_core
export FREEZE_WORK="$HOME/freeze-test"
vm --state-dir "$VM_STATE" stack up --build -f "$FREEZE_WORK/cluster.yaml"
bash "$FREEZE_WORK/install-cluster.sh"
bash "$FREEZE_WORK/steering.sh" prepare
bash "$FREEZE_WORK/roundtrip.sh"
bash "$FREEZE_WORK/steering.sh" verify
```

The three-node K3s cluster uses mlx5 for node addresses and its Flannel
interface. The cluster address is persisted in a matching systemd-networkd
configuration so service restarts cannot remove it. A separate user-mode
egress NIC downloads dependencies. Explicit
`nics: []` in the existing 0.6 stack format prevents an implicit default NIC.

Preparation installs two guest RX steering rules with ethtool on each mlx5
NIC: UDP port 39998 forwards to receive queue zero and port 39999 drops.
A service listens on both ports. Each node tests the next node in a ring;
allowed packets must echo and dropped packets must time out. Verification
compares rule listings and sends fresh packets without programming rules again.
The shared roundtrip also verifies Kubernetes identities, boot IDs, RAM/disk
markers, TPM state and workload reachability after deleting original machine
and device storage and restoring the bundle.

This exercises an independent Ethernet PF using the stock guest mlx5 driver.
The model's separate `TestCheckpointPreservesHWSForwardingAndDeletion` covers
GTA-programmed hardware steering graph state. Active VFs/SFs, remote firmware
authority and InfiniBand are outside this profile's checkpoint contract.
