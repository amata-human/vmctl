<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Devices

A virtual device supplies hardware behavior to a VM. It can connect several
VMs through named ports, with each port serving a role defined by the device.
Native devices are currently a prototype feature.

![A lab device instance pins a reusable package version and creates a separate device attachment for each VM. The attachments bind to named ports and list each other as peers. An optional Ethernet uplink connects the instance to a managed network.](diagrams/device-bindings.svg)

## Written in Go

Devices are written in Go using Vmctl's device SDK and compiled into reusable
shared libraries. You can build from local source or use a prebuilt package
from a registry.

## Declaring the host interface

The device's Go setup code declares the hardware interface presented to the
VM: its ports, PCI identity, registers, and interrupt capabilities.

Vmctl records these declarations in the package descriptor. It uses that
descriptor to configure attachments and checks that the loaded implementation
matches the declared interface.

## Dynamic attachment

A stack binds VMs to the device's ports. When a VM starts, Vmctl dynamically
loads the device library and creates the attachment. The guest interacts with
it as hardware through its driver.

Ordinary device attachments currently require VM startup; live hot-plug is
not supported.

## Network connectivity

A device can declare an optional Ethernet uplink. The stack connects that
uplink to a managed network, allowing the device to send and receive Ethernet
frames through Vmctl's network capability.

Vmctl manages the host networking behind that connection. Device code works
with frames rather than host interfaces.

## Lifecycle and versioning

A package is reusable; an instance belongs to a particular lab. Stopping the
stack retains the instance's identity. Teardown removes the instance while
keeping its package cached for reuse.

Instances pin a specific package version, so moving a registry tag does not
silently change an existing device. Applying a compatible package update
restarts attached running VMs while preserving the instance and its bindings.

See [device packages](../../device-packages.md) for versioning and updates,
[device setup](../../device-interfaces.md) for Go declarations, and
[native devices](../../native-devices.md) for stack configuration.
