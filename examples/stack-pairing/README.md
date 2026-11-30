<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Architecture-native lab network pairing

This minimal stack creates an ordinary managed network without requiring an
image or a running VM. It is the smallest example of the cross-host lab model:
keep aarch64 VMs on an arm64 host and x86_64 VMs on an amd64 host, then pair
the selected networks so those guests share one flat L2 segment.

```text
arm64 host / aarch64 VMs  <== paired fabric ==>  amd64 host / x86_64 VMs
```

Use the same file on two hosts when exercising the offline `vm network pair
offer`, `accept`, and `complete` exchange:

```sh
vm stack up -f examples/stack-pairing/vm.yaml
vm network pair offer --advertise HOST_A_IP:51820 fabric
```

The pair retains the selected network's isolated namespace. VMs attached to
`fabric` can be added later without changing the pair identity. Guests need no
WireGuard or VXLAN configuration; DHCP, ARP, broadcast, and non-IP Ethernet
traffic cross the pair.

Each host still owns its own state directory, image catalog, stacks, and VM
placement. The example creates no global lab object and does not distribute
images or machines. See the [lab model](../../docs/lab-model.md) and
[cross-host network guide](../../docs/cross-node-networks.md) for the complete
boundary and bilateral cleanup workflow.
