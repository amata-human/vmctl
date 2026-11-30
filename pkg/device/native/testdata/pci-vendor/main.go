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
	var data [24]byte
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
		return err
	}
	read := func(offset uint64, size uint32) uint64 {
		var v uint64
		for i := uint32(0); i < size; i++ {
			v |= uint64(data[offset+uint64(i)]) << (8 * i)
		}
		return v
	}
	write := func(offset, value uint64, size uint32) {
		for i := uint32(0); i < size; i++ {
			data[offset+uint64(i)] = byte(value >> (8 * i))
		}
	}
	if err := s.PCIVendorCapability(24, read, write); err != nil {
		return err
	}
	if err := s.OnReset(func() { data = [24]byte{} }); err != nil {
		return err
	}
	return s.Attach()
}
func init() {
	if err := native.RegisterSetup("pci-vendor-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
