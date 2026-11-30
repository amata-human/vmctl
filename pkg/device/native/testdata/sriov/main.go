// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/binary"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
	"log"
	"os"
)

func setupFunction(s *native.Setup, id uint16) error {
	if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: id}); err != nil {
		return err
	}
	if err := s.EnableDMA(); err != nil {
		return err
	}
	memory, err := s.Host().Memory()
	if err != nil {
		return err
	}
	ready := false
	count := uint16(2)
	read := func(uint64, uint32) uint64 {
		var bytes [8]byte
		if err := memory.Read(0, bytes[:]); err != nil {
			log.Printf("warning: test DMA read failed: %v", err)
			return 0
		}
		return binary.LittleEndian.Uint64(bytes[:])
	}
	write := func(offset, value uint64, _ uint32) {
		if offset == 8 {
			ready = value != 0
		}
		if offset == 16 {
			count = uint16(value & 0xffff)
		}
	}
	if err := s.BAR(4096, read, write); err != nil {
		return err
	}
	if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
		return err
	}
	if err := s.OnReset(func() { ready = false }); err != nil {
		return err
	}
	if id == 2 {
		if err := s.PCIVendorCapability(4, func(uint64, uint32) uint64 { return 0xaa000000 }, nil); err != nil {
			return err
		}
		if err := s.SRIOV(2, 3, func(vf *native.Setup, _ uint16) error { return setupFunction(vf, 3) }); err != nil {
			return err
		}
		if err := s.OnReady(func() bool { return ready }); err != nil {
			return err
		}
		if err := s.VFCapacity(func() uint16 { return count }); err != nil {
			return err
		}
	}
	return s.Attach()
}
func init() {
	if err := native.RegisterSetup("sriov-test", []string{"test", "peer"}, func(s *native.Setup) error { return setupFunction(s, 2) }); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
