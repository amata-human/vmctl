// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"log"
	"os"

	"github.com/NVIDIA/vmctl/devices/power_reset_controller/model"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

func init() {
	if err := native.RegisterSetup("power_reset_controller", []string{"host", "chip"}, setup); err != nil {
		log.Fatal(err)
	}
}

func setup(d *native.Setup) error {
	if d.Port() == "chip" {
		return d.AttachChip()
	}
	if err := d.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f1, ClassID: 0x0880, Revision: 0xff}); err != nil {
		return err
	}
	// A minimal ordinary native function. Power policy has no guest registers.
	if err := d.BAR(4096, func(uint64, uint32) uint64 { return 0 }, func(uint64, uint64, uint32) {}); err != nil {
		return err
	}
	if err := d.NoInterrupts(); err != nil {
		return err
	}
	// PCI/bus/function reset is not a VM system reset. Observe the latter through VMD.
	if err := d.OnReset(func() {}); err != nil {
		return err
	}
	var cancel context.CancelFunc
	var finished <-chan struct{}
	if err := d.OnClose(func() error {
		if cancel != nil {
			cancel()
			<-finished
		}
		return nil
	}); err != nil {
		return err
	}
	if err := d.OnAttach(func() error {
		cancel, finished = startPolicy(d.VMD())
		return nil
	}); err != nil {
		return err
	}
	return d.Attach()
}

func startPolicy(vmd device.VMD) (context.CancelFunc, <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	// This is the native attachment's asynchronous reporting boundary. Report
	// once when a worker fails; Close only cancels and joins it.
	go func() {
		defer close(finished)
		defer cancel()
		if err := run(ctx, vmd); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("power_reset_controller host: %v", err)
		}
	}()
	return cancel, finished
}

func run(ctx context.Context, vmd device.VMD) error {
	chip, err := vmd.Chip(ctx, "chip")
	if err != nil {
		return err
	}
	controller := model.Controller{Chip: chip}
	return vmd.WatchHost(ctx, controller.HostEvent)
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
