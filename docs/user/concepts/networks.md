<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Networks

A managed network is an Ethernet segment connecting VM network interfaces.
A VM can join multiple networks to participate in different parts of a lab.

![VM A and an appliance share Ethernet network A; VM B and a second appliance interface share network B. The appliance provides explicitly configured DHCP, DNS, and routing. Host-provided egress and published ports are separate access features.](diagrams/network-segments.svg)

## Example network topologies

The ToR example shows three separate managed Ethernet segments, one for each
child VM. The second example shows one segment shared by three VMs.

![A ToR switch VM has an interface on each of three separate Ethernet segments; each segment connects to one child VM.](diagrams/network-tor-cable.svg)

![A router provides a gateway to one shared Ethernet segment for VM 1, VM 2, and VM 3, which share a broadcast domain like devices on a home network.](diagrams/network-home-lan.svg)

## Connectivity and services

Networks carry Ethernet traffic. Services such as DHCP, DNS, and routing are
provided explicitly, usually by appliance VMs in the lab.

A stack can create its own networks or use existing networks. Networks owned
outside the stack retain their independent lifetime.

## Access beyond the lab

Host-provided egress gives a VM a separate path out of the lab.
[Port publishing](../publish-ports.md) makes a guest service accessible on the
host. These features are separate from the lab's managed networks.

You can [link a network to a host interface](../../network-links.md) or
[pair networks across hosts](../../cross-node-networks.md). Pairing extends
Ethernet connectivity while each host continues to manage its own resources.

See [Your first lab](../../../GETTING_STARTED.md) for a complete network with
appliance services.
