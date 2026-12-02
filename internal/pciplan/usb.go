// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package pciplan

import "strconv"

// USBPortsPerController is the default number of physical ports on qemu-xhci.
const USBPortsPerController = 4

// NativeUSBController identifies the shared controller for a USB peripheral.
func NativeUSBController(portIndex int) string {
	return "native-usb-controller-" + strconv.Itoa(portIndex/USBPortsPerController)
}
