<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Kubernetes VM runtime

This executable MicroK8s example runs two QEMU guests inside one ordinary pod
and links their admin and fabric networks to two Multus bridge-CNI transit
interfaces. A second pod stands in for NICo DHCP services and proves that both
guest MAC addresses traverse each shared CNI port.

Follow [Running `vm` in Kubernetes without host networking](../../docs/running-vmctl-in-k8s.md)
for prerequisites, the production boundary, commands, verification, recovery,
and teardown. The nested acceptance harness performs the focused walkthrough
on a disposable Ubuntu VM with MicroK8s.
