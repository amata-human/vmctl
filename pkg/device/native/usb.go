// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"io"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// OpenUSBServices opens a USB endpoint's attachment-scoped services. Call this
// from VMDeviceOpenUSB1, and close the returned grants after stopping the model.
func OpenUSBServices(path string, start func(string, device.Peers, device.VMD, map[string]string) error) (io.Closer, error) {
	return devicecore.OpenEndpoint(path, func(port string, peers device.Peers, vmd device.VMD, expected *device.PCIInterface, params map[string]string) error {
		if expected == nil || !expected.UsesUSB(params) {
			return setupError("attachment did not select USB")
		}
		return start(port, peers, vmd, params)
	})
}
