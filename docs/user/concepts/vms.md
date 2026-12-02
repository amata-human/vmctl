<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# VMs

A VM is a virtual machine with its own CPU, memory, and system disk. It runs a
guest operating system and can attach to [networks](networks.md),
[devices](devices.md), and additional [volumes](volumes.md).

`vm run` and `vm create` automatically assign a random, unique VM name when
you omit `--name`. Pass `--name <name>` at creation time to choose one yourself.
Use `vm ps` to see the names of running and frozen VMs. Use `vm ps -a` to
include stopped VMs, including ones you just created with `vm create`.

`vm ps` reports saved status and does not wait for a live process check or
recovery. A recently exited VM may briefly still appear as running. The daemon
updates that state through process-exit monitoring, asynchronous watch refreshes
queued by commands, and periodic recovery. See
[Daemon reconciliation interval](../../project-config.md#daemon-reconciliation-interval).

`vm run <image>` starts a VM in the background and prints its ID. To use its
serial console immediately after startup, run `vm run --attach <image>`.
Type `~.` at the start of a line to disconnect. You can reconnect to the
running VM with `vm machine console <name-or-ID>`.

## Machine commands

Use `vm machine ls -a` to list every VM. The top-level shortcuts and grouped
commands accept the same flags and selectors. For example, `vm stop web db`
and `vm machine stop web db` stop the two machines in order. A lifecycle
command prints the ID after each successful transition and stops at the first
error. A target can be a name, a full ID, or a unique ID prefix.

`vm machine inspect web` prints one JSON object. Pass several targets for a
JSON array in argument order, or use `--format text` for a table.

## Familiar container concepts

If you have used containers, many Vmctl concepts will feel familiar:

| Container concept | Vmctl equivalent |
| --- | --- |
| Image | A reusable image that provides the starting disk contents. |
| Container instance | A VM created from an image, with its own writable state. |
| Named volume | Storage that survives removal of the instance. |
| Container network | A named network connecting instances. |
| Compose application | A stack describing related instances and their resources. |

The workflow is similar: build or pull an image, create instances, connect their
resources, and manage them together. These are conceptual parallels; each
resource's page explains Vmctl's behavior.

Two major differences from Docker containers are that Vmctl can emulate devices
and interact with VM firmware. This supports workflows such as network booting
a guest.

## Images and writable disks

A VM starts from a reusable [image](images.md). Each VM has its own writable
system disk, so changes inside one VM do not change the image or other VMs.

![VM 1 and VM 2 start from the same reusable image and keep separate writable system disks. A named volume attaches to VM 2 and survives its removal.](diagrams/vm-disks.svg)

Stopping a VM preserves its disk. Removing the VM deletes that disk and its
contents. Named volumes have a separate lifetime and survive machine removal.

## VMs in a stack

A [stack](stacks.md) groups VMs and their resources on one host. It lets you manage them as
a unit. A lab can span multiple stacks and hosts; you choose where each stack
runs.

Start with [Your first VM](../first-vm.md), then
[Manage a stack](../manage-stacks.md).
