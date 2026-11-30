<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Boot a VM over the network with PXE

This lab uses ordinary VMs to provide NAT, DHCP, PXE boot, and an Ubuntu
workload. Choose it to explore how network services can install a VM over the
network, with the infrastructure and workload visible as separate machines.

## Before you start

Use a Linux host with Vmctl configured, usable KVM (`/dev/kvm`), and internet
access. From the Vmctl repository root, start the lab:

```sh
./examples/simple-pxe/run.sh
```

The script builds the required Ubuntu base and lab images, starts the four VMs,
then verifies that the installed workload is reachable. Inspect the running
VMs and the workload OS with:

```sh
vm ps
vm shell workload -- cat /etc/os-release
```

When finished, remove the stack resources:

```sh
vm stack down -f examples/simple-pxe/vm.yaml
```

See the [PXE lab README](../../../examples/simple-pxe/README.md) for the
network layout, image details, provisioning flow, and validation scope.
