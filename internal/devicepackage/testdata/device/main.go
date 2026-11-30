// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package main is a minimal two-port device for package build tests.
package main

import (
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

func init() {
	if err := native.RegisterSetup("fixture", []string{"left", "right"}, setup); err != nil {
		log.Fatal(err)
	}
}

func setup(s *native.Setup) error {
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0, ClassID: 0x0880}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
		return err
	}
	if s.Port() == "right" {
		if err := s.NoInterrupts(); err != nil {
			return err
		}
	}
	if err := s.OnReset(func() {}); err != nil {
		return err
	}
	return s.Attach()
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
