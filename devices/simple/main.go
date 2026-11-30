// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"log"
	"os"

	"github.com/NVIDIA/vmctl/devices/simple/model"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

func init() {
	if err := native.RegisterSetup("simple", []string{"left", "right"}, setup); err != nil {
		log.Fatal(err)
	}
}

func setup(d *native.Setup) error {
	m, err := model.New(d.Port(), d.Host(), d.Peers(), d.VMD())
	if err != nil {
		return err
	}
	if err := d.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0, ClassID: 0x0880, Revision: 0xff}); err != nil {
		return err
	}
	if err := d.BAR(4096, func(offset uint64, size uint32) uint64 { return m.Read(0, offset, size) }, func(offset, value uint64, size uint32) { m.Write(0, offset, value, size) }); err != nil {
		return err
	}
	if err := d.INTx(m.IRQ); err != nil {
		return err
	}
	if err := d.OnReset(m.Reset); err != nil {
		return err
	}
	return d.Attach()
}

// 'vm devices build' runs this executable to record the declared interface.
// QEMU loads its shared-library build, which runs init and invokes setup for
// each attachment.
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
