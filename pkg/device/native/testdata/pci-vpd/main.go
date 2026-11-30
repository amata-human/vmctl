// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/binary"
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

func setup(s *native.Setup) error {
	// Identifier, read-only PN/SN/checksum records, then the end tag.
	data := [64]byte{0x82, 8, 0, 'V', 'P', 'D', ' ', 'T', 'e', 's', 't',
		0x90, 26, 0, 'P', 'N', 8, 'P', 'A', 'R', 'T', '0', '0', '0', '1',
		'S', 'N', 8, 'S', 'E', 'R', 'I', 'A', 'L', '0', '1', 'R', 'V', 1, 0, 0x78}
	for _, b := range data[:39] {
		data[39] -= b
	}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	// A scratch register proves reset and instance isolation separately from
	// the immutable identity.
	var scratch uint64
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return scratch }, func(_ uint64, value uint64, _ uint32) { scratch = value }); err != nil {
		return err
	}
	if err := s.PCIVPD(uint32(len(data)), func(offset uint32) uint32 { return binary.LittleEndian.Uint32(data[offset:]) }); err != nil {
		return err
	}
	if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
		return err
	}
	if err := s.PCIVendorCapability(8, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
		return err
	}
	if err := s.OnReset(func() { scratch = 0 }); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("pci-vpd-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
