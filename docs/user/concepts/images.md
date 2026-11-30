<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Images and layers

An image is a reusable, immutable base for a [VM](vms.md). Multiple VMs can
start from the same image while keeping their own writable disks.

## Building on a base

A root image has no parent. A child image adds a layer of changes to an
existing image. For example, you can build a service image on top of an
operating-system image.

Images can share parent layers. Build caching reuses unchanged inputs to
avoid repeating work.

![A root operating-system image has no parent. A web service image and a DHCP service image each add their own software layer on top of that root.](diagrams/image-parents.svg)

## Reuse and lifetime

Names and tags select image versions. An existing VM keeps its selected
version even when a tag changes. Images remain available after stack teardown,
and layers are retained while other images or VMs need them.

Images can be transferred between hosts for reuse. This transfers the reusable
base, not a running VM or its data volumes.

See [Build and reuse images](../build-images.md),
[Transfer images](../../image-transfer.md), and the
[layering reference](../../image-layering.md).
