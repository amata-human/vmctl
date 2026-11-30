<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Simple PXE acceptance

The simple-PXE example is accepted as a single-host lab when the checked-in
declarative stack can build and start four detached VMs on the implicit
`default` flat L2 network.

```sh
vm stack validate -f examples/simple-pxe/vm.yaml
just library-build ubuntu-26.04-amd64
just library-build nat
just library-build pxe
just library-build dhcp
vm stack up --build -f examples/simple-pxe/vm.yaml
```

The stack reuses the NAT, PXE, and DHCP catalog images under `library/`. Their
shared Ubuntu parent remains an explicit prerequisite because image layers do
not recursively build or pull parents. The stack supplies `10.77.0.0/24` to
each service at first boot; DHCP serves `.10` through `.253`. The
workload begins with an empty qcow2 disk, PXE boots from the infrastructure
VMs, unattended-installs `ubuntu-server-minimal` from official Ubuntu 26.04
amd64 netboot artifacts, and reboots from disk. QEMU's one-shot boot order is
network first, disk thereafter.

After `stack up --build`, this acceptance probe must succeed:

```sh
vm shell workload
```

Stack `wait_ready` waits without attaching. The demo script must not invoke
QEMU, image tools, bridge tools, firewall tools, download tools, sleeps, or
polling loops directly.
