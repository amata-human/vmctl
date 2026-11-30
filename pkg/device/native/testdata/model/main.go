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

type model struct{ values [6]uint64 }

func (m *model) Read(bar uint32, _ uint64, _ uint32) uint64 {
	if bar >= uint32(len(m.values)) {
		return 0
	}
	return m.values[bar]
}
func (m *model) Write(bar uint32, _, value uint64, _ uint32) {
	if bar < uint32(len(m.values)) {
		m.values[bar] = value
	}
}
func (m *model) Reset() { m.values = [6]uint64{} }
func (m *model) IRQ() bool {
	for _, value := range m.values {
		if value != 0 {
			return true
		}
	}
	return false
}

func setup(s *native.Setup) error {
	if len(s.Peers().List()) != 0 {
		return fmt.Errorf("unexpected attachment")
	}
	if s.Peers().TrySend("unknown", []byte{1}) != device.SendUnauthorized {
		return fmt.Errorf("unauthorized destination accepted")
	}
	m := &model{}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	for bar := range uint32(6) {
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
	if err := native.RegisterSetup("model-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
