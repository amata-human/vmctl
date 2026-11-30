<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Stacks

A stack describes a group of related VMs and resources in YAML. It brings
images, networks, devices, and volumes together into a reproducible environment
on one host.

Format `"1.0"` declares VMs in a top-level `machines` map. Use
`vm stack validate --file vm.yaml` to validate it and `vm stack config --file vm.yaml`
to print its normalized form. Runtime operations such as `vm stack up` currently
use the 0.x formats, which declare VMs under `vms`.

## Relationships and startup

The stack describes what each VM uses and which machines it depends on.
Vmctl uses those relationships to prepare resources and start machines in
dependency order, with configured readiness checks.

![Vmctl reads a stack definition and manages its resources on one host. In this example, VM 1 passes its configured readiness check before the dependent VM 2 starts; both attach to the same Ethernet network.](diagrams/stack-resources.svg)

## Ownership and lifetime

A stack owns the resources it creates and can also use resources managed
outside it. You can build, start, stop, and tear down the group through one
stack definition.

Stopping preserves the machines and their writable disks. Teardown removes
owned machines and their system disks, while reusable images and named volumes
remain unless separately removed. Resources owned outside the stack keep their
independent lifetime.

## Stacks and labs

A lab is the environment you want to reproduce. It can use one stack or several.
Each stack runs on one host; you choose placement and connect networks explicitly
when a lab spans hosts.

See [Manage a stack](../manage-stacks.md) to run, inspect, and clean up a lab.
