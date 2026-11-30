// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// This driverless fixture exercises PCI VPD migration after a completed read.
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

type state struct{ Value uint64 }

func (*state) Freeze(context.Context) error             { return nil }
func (m *state) Serialize() (json.RawMessage, error)    { return json.Marshal(m) }
func (m *state) Deserialize(data json.RawMessage) error { return json.Unmarshal(data, m) }
func (*state) Resume(context.Context) error             { return nil }
func setupFunction(s *native.Setup, id uint16) error {
	m := &state{}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1b36, DeviceID: id, ClassID: 0xff00}); err != nil {
		return err
	}
	if err := s.EnableDMA(); err != nil {
		return err
	}
	if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return m.Value }, func(_ uint64, v uint64, _ uint32) { m.Value = v }); err != nil {
		return err
	}
	if err := s.OnReset(func() { m.Value = 0 }); err != nil {
		return err
	}
	return s.Checkpoint(m)
}
func setup(s *native.Setup) error {
	if err := setupFunction(s, 0x1010); err != nil {
		return err
	}
	if err := s.PCIVPD(64, func(offset uint32) uint32 { return 0x51a70000 | offset }); err != nil {
		return err
	}
	return s.Attach()
}
func init() {
	if err := native.RegisterSetup("checkpoint-vpd", []string{"host"}, setup); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
