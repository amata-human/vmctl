// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"log"
	"os"
	"sync/atomic"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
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
	var work atomic.Uint64
	var irq uint64
	kick, stop, done := make(chan uint64, 1), make(chan struct{}), make(chan struct{})
	var started bool
	notifier, err := s.OnEvent(func() error {
		value := work.Swap(0)
		if value == 0 {
			return nil
		}
		if value == 255 {
			return errors.New("fixture event failed")
		}
		if err := memory.Write(0x100, []byte{byte(value & 0xff)}); err != nil {
			return err
		}
		irq = 1
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return work.Load() }, func(_ uint64, value uint64, _ uint32) { kick <- value }); err != nil {
		return err
	}
	if err := s.MSIX(1, func() uint64 { result := irq; irq = 0; return result }); err != nil {
		return err
	}
	if err := s.OnReset(func() { work.Store(0); irq = 0 }); err != nil {
		return err
	}
	if err := s.OnClose(func() error {
		if started {
			close(stop)
			<-done
		}
		notifier.Notify() // Revocation must precede model cleanup.
		return nil
	}); err != nil {
		return err
	}
	return s.OnAttach(func() error {
		started = true
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case value := <-kick:
					work.Store(value)
					notifier.Notify()
				}
			}
		}()
		return nil
	})
}

func setup(s *native.Setup) error {
	if err := setupFunction(s, 2); err != nil {
		return err
	}
	if err := s.SRIOV(1, 3, func(vf *native.Setup, _ uint16) error {
		if err := setupFunction(vf, 3); err != nil {
			return err
		}
		return vf.Attach()
	}); err != nil {
		return err
	}
	return s.Attach()
}

func init() {
	if err := native.RegisterSetup("events-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
