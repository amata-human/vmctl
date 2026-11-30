// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
	"log"
	"os"
)

func setup(s *native.Setup) error {
	var pending uint64
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return pending }, func(_ uint64, value uint64, _ uint32) { pending |= value }); err != nil {
		return err
	}
	if err := s.MSIX(64, func() uint64 { v := pending; pending = 0; return v }); err != nil {
		return err
	}
	if err := s.OnReset(func() { pending = 0 }); err != nil {
		return err
	}
	return s.Attach()
}
func init() {
	if err := native.RegisterSetup("msix-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
