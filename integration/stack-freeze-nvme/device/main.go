// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// A driverless checkpointable PCI function selects the managed native runtime,
// as on Spark4, without requiring an external device package for this fixture.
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

func setup(s *native.Setup) error {
	m := &state{}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1b36, DeviceID: 0x1012, ClassID: 0xff00}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return m.Value }, func(_ uint64, value uint64, _ uint32) { m.Value = value }); err != nil {
		return err
	}
	if err := s.OnReset(func() { m.Value = 0 }); err != nil {
		return err
	}
	if err := s.Checkpoint(m); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("checkpoint-nvme", []string{"host"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
