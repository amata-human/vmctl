// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

type model struct{ memory, other device.Memory }

var previous device.Memory

func unavailable(memory device.Memory) error {
	for _, transfer := range []func(uint64, []byte) error{memory.Read, memory.Write} {
		if err := transfer(0, []byte{0}); !errors.Is(err, native.ErrDMAUnavailable) {
			return fmt.Errorf("expected unavailable DMA, got %v", err)
		}
	}
	return nil
}

func setup(s *native.Setup) error {
	if err := s.EnableDMA(); err != nil {
		return err
	}
	memory, err := s.Host().Memory()
	if err != nil {
		return err
	}
	if err := unavailable(memory); err != nil {
		return err
	}
	m := &model{memory: memory}
	if err := s.OnAttach(func() error {
		m.other, previous = previous, memory
		return nil
	}); err != nil {
		return err
	}
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(offset uint64, size uint32) uint64 { return m.Read(0, offset, size) }, func(offset, value uint64, size uint32) { m.Write(0, offset, value, size) }); err != nil {
		return err
	}
	if err := s.INTx(m.IRQ); err != nil {
		return err
	}
	if err := s.OnReset(m.Reset); err != nil {
		return err
	}
	return s.Attach()
}

func (m *model) Read(_ uint32, offset uint64, _ uint32) uint64 {
	var data [8]byte
	if err := m.memory.Read(offset, data[:]); err != nil {
		log.Fatal(err)
	}
	return binary.LittleEndian.Uint64(data[:])
}

func (m *model) Write(_ uint32, offset, value uint64, _ uint32) {
	switch offset {
	case 8: // An unmapped transaction preserves its frontend result.
		err := m.memory.Read(8192, []byte{0})
		var fault *native.DMAFault
		if !errors.Is(err, native.ErrDMATransfer) || !errors.As(err, &fault) || fault.Status != 8 {
			log.Fatalf("expected DMA decode fault: %v", err)
		}
	case 16: // Even while a callback is active, a Go worker cannot enter QEMU.
		result := make(chan error, 1)
		go func() { result <- unavailable(m.memory) }()
		if err := <-result; err != nil {
			log.Fatal(err)
		}
	case 24, 32:
		address, data := ^uint64(0), make([]byte, 2)
		if offset == 32 {
			address, data = 0, make([]byte, device.MaxDMATransfer+1)
		}
		for _, transfer := range []func(uint64, []byte) error{m.memory.Read, m.memory.Write} {
			if err := transfer(address, data); err == nil || err.Error() != "device DMA transfer exceeds its size or address limit" {
				log.Fatalf("expected rejected transfer: %v", err)
			}
		}
	case 40:
		if err := m.memory.Read(^uint64(0), nil); err != nil {
			log.Fatal(err)
		}
		if err := m.memory.Write(^uint64(0), nil); err != nil {
			log.Fatal(err)
		}
	case 48: // A different instance's callback cannot use a retained capability.
		if err := unavailable(m.other); err != nil {
			log.Fatal(err)
		}
	case 56: // The frontend has deliberately not entered a callback.
		if err := unavailable(m.memory); err != nil {
			log.Fatal(err)
		}
	default:
		var data [8]byte
		binary.LittleEndian.PutUint64(data[:], value)
		if err := m.memory.Write(offset, data[:]); err != nil {
			log.Fatal(err)
		}
	}
}

func (m *model) Reset() {
	if err := m.memory.Write(0, make([]byte, 8)); err != nil {
		log.Fatal(err)
	}
}

func (m *model) IRQ() bool {
	var data [8]byte
	if err := m.memory.Read(0, data[:]); err != nil {
		log.Fatal(err)
	}
	return binary.LittleEndian.Uint64(data[:]) != 0
}

func init() {
	if err := native.RegisterSetup("dma-test", []string{"test", "peer"}, setup); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
