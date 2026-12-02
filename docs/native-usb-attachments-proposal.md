<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Support USB-only attachments for native device ports

## Motivation

A native package can currently expose a PCI function or declare a chip port for VM control. A USB peripheral on a BMC board needs a model that can start without a PCI function. The BMC must discover it through its emulated USB host controller even when the managed machine is powered off.

## Proposed behavior

A package declares its supported port interfaces. When a device instance is configured, the package selects an interface from its declaration. Planning and runtime must agree on the selection. Existing package descriptors retain their current meaning. The planner checks the selected interface against the VM board and reports the VM, board, port and missing capability on failure.

The USB attachment owns model startup and shutdown with the guest-facing VM. Evaluate QEMU USB redirection for the transport before introducing another backend. Device-specific parameter names and USB protocol implementation belong in the package.

## Acceptance criteria

- A generic native USB peripheral enumerates on a supported guest USB controller without allocating a PCI function for the peripheral.
- Unsupported attachments fail during planning with an actionable diagnostic.
- Existing native PCI packages keep their descriptor and launch behavior.
- Stopping and restarting the VM releases the previous endpoint and permits fresh enumeration.

Firmware enumeration with the managed DPU powered off belongs to the follow-up RShim package test.

## Testing the implementation

Run the firmware acceptance test on a Linux native-package build host with Go,
a C compiler, vmctl-enabled QEMU and AAVMF. The test builds a generic USB-only
package, generates its PCI controller and USB launch arguments using the core
planner, and waits for the guest firmware to configure the peripheral. It
stops QEMU and repeats the check in the same runtime directory.

```sh
VMCTL_TEST_USB_QEMU=/path/to/qemu-system-aarch64 \
VMCTL_TEST_USB_FIRMWARE=/usr/share/AAVMF/AAVMF_CODE.fd \
go test -count=1 -run '^TestNativeUSBFirmwareEnumeration$' -v ./internal/clients/qemu
```
