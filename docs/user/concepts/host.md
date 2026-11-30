<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Host

A host is the Linux environment that supplies CPU, memory, storage, networking,
and virtualization support for VMs. It can be a physical machine or a VM.

## Running workloads

The host runs the user's [daemon and runtime](runtime.md) and supplies the
resources used by the lab. Your stack describes the machines you want to run.

![A physical Host A runs its own daemon, a VM, and an exported network that exposes a host-visible veth. Host B is a nested VM inside Host A and runs its own daemon and VMs; a Host B VM can access the internet through NAT egress.](diagrams/host-resources.svg)

## Placement across hosts

Each host manages its own resources. For a multi-host lab, you choose where
workloads run, make images available there, and connect the required networks.
Vmctl does not schedule VMs across hosts or synchronize their stack files.
