<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Daemon and runtime

The per-user daemon manages operations such as starting VMs and building
images. The `vm` CLI sends requests to it.

The runtime consists of the host processes that run VMs and provide their
networking. These processes have a separate lifetime from the daemon.

![The Vmctl CLI sends requests to one per-user daemon, which manages separate resource catalogs containing images and volumes and independent runtime processes for VMs and networks. Cards use matching colors for each resource type. Saved resources remain when the daemon stops, and launched VMs can keep running.](diagrams/daemon-runtime.svg)

## Resource ownership

One daemon can manage several resource catalogs for the same user. Each catalog
keeps its own machines, images, and networks. A project selects which catalog
it uses.

The daemon runs with the user's permissions and manages resources on that
[host](host.md).

## State and running processes

Stopping the daemon does not remove a lab. Saved resources remain, and
successfully launched VMs can continue running. The daemon reconciles saved
state with running processes when it starts and during operation.

Use VM or stack lifecycle operations to stop or remove lab resources.

See [installation](../installation.md),
[project configuration](../../project-config.md), and the
[runtime reference](../../runtime-daemon.md) for setup and recovery details.
