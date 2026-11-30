<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Labs, stacks, images, and networks

A **lab** is the environment you are trying to reproduce: machines, services,
network segments, and their connections. A **stack** is one host-local YAML
slice of that environment.

| Resource | What it represents | Lifetime |
| --- | --- | --- |
| Image | Reusable operating system or service base | Retained after stack teardown |
| Machine | A VM with its own writable disk | Retained by stop; removed by teardown |
| Network | A private Ethernet segment | Owned by its creating stack or operator |
| Named volume | Persistent block storage | Retained by ordinary stack teardown |
| Port publication | Host address and TCP or UDP port that forward to a guest service | Remembered across machine restarts |

## Networking is explicit

A managed lab network carries Ethernet frames. Creating one does not supply
DHCP, routing, DNS, or NAT. Those services can run in appliance VMs, as shown in
[Your first lab](../../GETTING_STARTED.md).

`allow_egress` gives a VM a separate interface for external traffic.
A published port forwards traffic through that interface. For Ethernet
access to the private segment itself, use `vm publish <network>` to create a
host interface on the segment. See [port publishing](publish-ports.md) and
[host network exports](../network-exports.md).

## Ownership controls cleanup

Stacks own the resources they create. Let the stack create its declared
networks rather than creating identically named imperative networks first.
Use `stack stop` to retain machines and disks, and `stack down` when the lab's
machines and their writable disks can be removed.

## Multiple hosts remain explicit

Each host runs its own stacks. You place architecture-native workloads on the
appropriate host and pair selected networks when they need to share a segment.
Vmctl does not schedule machines across hosts or synchronize stack files.

Read the [lab model](../lab-model.md) and
[cross-host network guide](../cross-node-networks.md) for the full boundary.
