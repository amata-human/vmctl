<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Vmctl Documentation

**Vmctl is Docker for VMs.**

Rack-scale software and distributed operating systems need more than a single
process to develop and test. Vmctl brings those environments to your machine
with a familiar workflow: define a topology, bring it up, inspect it, and share it.

The goal is to make an entire datacenter deployable locally—from the BMCs
managing your compute nodes to the ASICs inside your switches.

## Get started

[Prepare your host](components/core/docs/user/installation.md), then
[run your first VM](components/core/docs/user/first-vm.md). Continue with
[Your first lab](components/core/GETTING_STARTED.md) to connect multiple machines.

## Decide what to model

Use Vmctl when the behavior you want to explore spans machines, networks, or
virtual hardware. You might need a management controller beside a compute
node, an appliance between network segments, or a device shared by several VMs.

The [concepts](components/core/docs/user/concepts/vms.md) explain what each
resource lets you model and when to use it. Start with the parts your experiment
needs, then bring them together in a [stack](components/core/docs/user/concepts/stacks.md).

## Explore what's possible

The [example labs](https://github.com/NVIDIA-dev/vmctl-examples) show ways to
combine these pieces: NICo topologies, DPF provisioning, and BMC management.
Browse them for ideas, then adapt a design to the question you want to answer.
Reusable images and devices live in the
[component library](https://github.com/NVIDIA-dev/vmctl-library).

## Explore the YAML schema

The [YAML schema documentation](components/core/docs/schema/index.md) is generated
from the schema sources, including its descriptions, examples, and field reference.

Once you have a lab, the [guides](components/core/docs/user/manage-stacks.md)
help you run and inspect it.

```{toctree}
:hidden:
:maxdepth: 3

components/index
```
