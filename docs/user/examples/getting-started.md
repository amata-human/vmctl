<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Start with a private network lab

This lab connects an Ubuntu VM to a private network with DHCP and NAT. It is a
small way to see Vmctl's networking model in action: the network is a layer-2
bridge, while ordinary NAT and DHCP VMs provide the services.

## Before you start

Install Vmctl first by following the [host setup guide](../installation.md).
The [full Getting Started tutorial](../../../GETTING_STARTED.md) explains the
stack's image layers and networking model. Run the commands below from the Vmctl
repository root.

## Start and verify the lab

Build the Ubuntu base image, then build the service layers and start the stack:

```sh
vm image build \
  -t library/ubuntu-26.04-amd64:latest \
  library/roots/ubuntu-26.04-amd64/build
vm stack up --build -f examples/getting-started/stack.yaml
```

Inspect the stack and check the Ubuntu VM's route to the NAT VM:

```sh
vm stack ps -f examples/getting-started/stack.yaml
vm shell ubuntu -- ip route
vm shell ubuntu -- ping -c 3 10.78.0.1
```

When finished, stop the VMs and remove the stack-owned network:

```sh
vm stack down -f examples/getting-started/stack.yaml
```

For the full walkthrough, including host setup, shell access, and additional
checks, see [Getting Started](../../../GETTING_STARTED.md). The lab definition
is [`examples/getting-started/stack.yaml`](../../../examples/getting-started/stack.yaml).
