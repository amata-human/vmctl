// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

func setup(s *native.Setup) error {
	var values [6][2]uint64
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	for region := range values {
		read := func(offset uint64, size uint32) uint64 {
			if offset >= 16 || offset%8 != 0 || size != 8 {
				return 0
			}
			return values[region][offset/8]
		}
		write := func(offset, value uint64, size uint32) {
			if offset < 16 && offset%8 == 0 && size == 8 {
				values[region][offset/8] = value
			}
		}
		if err := s.BAR(4096, read, write); err != nil {
			return err
		}
	}
	if err := s.INTx(func() bool { return values != [6][2]uint64{} }); err != nil {
		return err
	}
	if err := s.OnReset(func() { values = [6][2]uint64{} }); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("setup-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
