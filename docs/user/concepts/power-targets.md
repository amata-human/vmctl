<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Power targets

A power target is the VM that a baseboard management controller (BMC) VM is
authorized to control. Both the controller and its target are ordinary
[VMs](vms.md).
The stack YAML file establishes this relationship by binding the controller to
its target.

![A BMC controller VM sends requests through the Vmctl daemon, which enforces its binding to one target VM. Permitted actions are power control, one-time boot selection, and virtual-media operations.](diagrams/power-targets.svg)

## A management relationship

The controller can manage its target's power and select a one-time boot source.
Virtual-media operations use the same relationship to identify the target.
This models a machine with a separate management controller.

## Scoped control

The relationship grants control over one specific VM. The
[daemon](runtime.md) enforces that boundary; the controller does not gain
general access to other machines or host operations.

See [power-control configuration](../../stack-file-specification.md#dependencies-and-power-control)
for startup and binding rules, and [virtual media](../../virtual-media.md) for
media behavior.
