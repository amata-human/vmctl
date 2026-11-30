<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Volumes

A named volume is persistent block storage separate from a VM's system disk.
Use one for data that must survive replacing a VM or taking a stack down.

![A named volume survives removal of the original VM and can attach to its replacement as an additional disk. Only one VM can hold the attachment at a time; deleting the volume is a separate explicit action.](diagrams/volume-lifetime.svg)

## Storage inside the guest

A VM sees an attached volume as an additional disk. New volumes are empty;
you choose their partition layout, filesystem, and mount points inside the
guest.

A volume belongs to at most one VM attachment at a time. Stopping the VM
preserves that attachment.

## Independent lifetime

Removing a VM or performing ordinary stack teardown keeps its named volumes.
Deleting those volumes is a separate, explicit choice.

This lets you replace a VM's operating-system image while retaining its data.

See the [volume reference](../../stack-file-specification.md#volumes) for
configuration, attachment rules, and removal commands.
