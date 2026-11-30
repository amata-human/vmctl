// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"log"
	"os"

	"github.com/NVIDIA/vmctl/integration/tests/devices/testdata/model"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

// Reuse the simple device's protocol with SEND and RECEIVE in separate banks.
type splitModel struct{ original device.Model }

func (m *splitModel) Read(region uint32, offset uint64, size uint32) uint64 {
	if region > 1 || offset != 0 {
		return 0
	}
	return m.original.Read(0, uint64(region)*8, size)
}

func (m *splitModel) Write(region uint32, offset, value uint64, size uint32) {
	if region <= 1 && offset == 0 {
		m.original.Write(0, uint64(region)*8, value, size)
	}
}

func (m *splitModel) Reset()    { m.original.Reset() }
func (m *splitModel) IRQ() bool { return m.original.IRQ() }

func setup(s *native.Setup) error {
	original, err := model.New(s.Port(), s.Host(), s.Peers(), s.VMD())
	if err != nil {
		return err
	}
	m := &splitModel{original: original}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0, ClassID: 0x0801, Revision: 2}); err != nil {
		return err
	}
	for region := range uint32(2) {
		if err := s.BAR(uint64(4096)<<region,
			func(offset uint64, size uint32) uint64 { return m.Read(region, offset, size) },
			func(offset, value uint64, size uint32) { m.Write(region, offset, value, size) }); err != nil {
			return err
		}
	}
	if err := s.INTx(func() bool { return m.IRQ() }); err != nil {
		return err
	}
	if err := s.OnReset(m.Reset); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("split-doorbell", []string{"left", "right"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
