// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package main

import (
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
	"log"
	"os"
)

func init() {
	if err := native.RegisterSetup("bar-memory", []string{"test"}, setup); err != nil {
		log.Fatal(err)
	}
}
func setup(s *native.Setup) error {
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	var r *native.BARRegister32
	if err := s.BAR(8192, func(uint64, uint32) uint64 { return 42 }, func(offset, value uint64, size uint32) {
		if offset == 4096 && size == 4 {
			r.Store(uint32(value&0xffffffff) + 1)
		}
	}); err != nil {
		return err
	}
	memory, err := s.BARReadMemory(0, 4096, 4096)
	if err != nil {
		return err
	}
	r, err = memory.Register32(0, 0x12345678)
	if err != nil {
		return err
	}
	if err := s.OnReset(func() { r.Store(7) }); err != nil {
		return err
	}
	return s.Attach()
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
