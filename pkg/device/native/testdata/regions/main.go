// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

type model struct{ values [2][2]uint64 }

func (m *model) Read(region uint32, offset uint64, size uint32) uint64 {
	if region >= 2 || offset >= 16 || offset%8 != 0 || size != 8 {
		return 0
	}
	return m.values[region][offset/8]
}

func (m *model) Write(region uint32, offset, value uint64, size uint32) {
	if region < 2 && offset < 16 && offset%8 == 0 && size == 8 {
		m.values[region][offset/8] = value
	}
}

func (m *model) Reset()    { m.values = [2][2]uint64{} }
func (m *model) IRQ() bool { return m.values != [2][2]uint64{} }

func setup(s *native.Setup) error {
	if len(s.Peers().List()) != 0 {
		return fmt.Errorf("unexpected attachment")
	}
	m := &model{}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	for bar := range uint32(2) {
		if err := s.BAR(4096, func(offset uint64, size uint32) uint64 { return m.Read(bar, offset, size) }, func(offset, value uint64, size uint32) { m.Write(bar, offset, value, size) }); err != nil {
			return err
		}
	}
	if err := s.INTx(m.IRQ); err != nil {
		return err
	}
	if err := s.OnReset(m.Reset); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("regions-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
