<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Vmctl user guides

Start with [installation and host setup](installation.md), then create your
[first VM](first-vm.md) or follow the [Getting Started lab](../../GETTING_STARTED.md)
to connect an Ubuntu VM to a private network with DHCP and NAT.

The [examples catalog](https://github.com/NVIDIA-dev/vmctl-examples/blob/main/README.md)
helps you choose a lab and explains what each one demonstrates. Vmctl's
[getting started lab guides](examples/getting-started.md) cover the runnable
private-network, PXE, and MicroK8s examples; their READMEs contain the full
lab details.

## Guides

| Guide | Use it to |
| --- | --- |
| [Manage a stack](manage-stacks.md) | Validate, start, inspect, and stop stack resources. |
| [Build and reuse images](build-images.md) | Build images and understand how to reuse them. |
| [Transfer images](../image-transfer.md) | Export and import images between Vmctl state directories. |
| [Publish a port](publish-ports.md) | Forward a host TCP or UDP port to a VM service. |
| [Connect hosts](connect-hosts.md) | Pair managed networks across two hosts. |
| [Private network lab](examples/getting-started.md) | Run an Ubuntu VM with private networking, DHCP, and NAT. |
| [PXE boot lab](examples/pxe.md) | Boot a workload VM over the network. |
| [MicroK8s lab](examples/microk8s.md) | Add a thin MicroK8s layer to extend the Ubuntu library image and run it in a VM. |

See the [full navigation](../docs.toml) for host setup details, compatibility,
concepts, and reference documentation.
