// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/NVIDIA/vmctl/integration/tests/devices/testdata/model"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/native"
)

// The fixture reuses the simple doorbell and exposes connected-peer count at
// offset 0x10 so the probe can wait for the complete membership before sending.
// Doorbells use the last BAR; scratch registers in every BAR test routing.
type membership struct {
	device.Model
	peers   device.Peers
	sizes   []uint64
	scratch [6][2]uint64
	memory  device.Memory
	dma     [5]uint64 // source, destination, length, command, status
}

func (m *membership) Read(bar uint32, offset uint64, size uint32) uint64 {
	if int(bar) >= len(m.sizes) || size != 8 {
		return 0
	}
	if bar == 0 && offset >= 0x40 && offset <= 0x60 && offset%8 == 0 {
		return m.dma[(offset-0x40)/8]
	}
	if offset == 0x20 {
		return m.scratch[bar][0]
	}
	if offset == m.sizes[bar]-8 {
		return m.scratch[bar][1]
	}
	if int(bar) != len(m.sizes)-1 {
		return 0
	}
	if offset == 0x10 {
		var count uint64
		for _, peer := range m.peers.List() {
			if peer.Connected {
				count++
			}
		}
		return count
	}
	return m.Model.Read(0, offset, size)
}

func (m *membership) Write(bar uint32, offset, value uint64, size uint32) {
	if int(bar) >= len(m.sizes) || size != 8 {
		return
	}
	if bar == 0 && offset >= 0x40 && offset <= 0x58 && offset%8 == 0 {
		m.dma[(offset-0x40)/8] = value
		if offset == 0x58 {
			m.dma[4] = 0
			if m.memory == nil {
				m.dma[4] = 2
			} else if err := m.copyDMA(); err != nil {
				m.dma[4] = 1
				log.Printf("warning: rejected guest DMA request: %v", err)
			}
		}
		return
	}
	switch offset {
	case 0x20:
		m.scratch[bar][0] = value
	case m.sizes[bar] - 8:
		m.scratch[bar][1] = value
	default:
		if int(bar) == len(m.sizes)-1 {
			m.Model.Write(0, offset, value, size)
		}
	}
}

func (m *membership) Reset() {
	m.scratch = [6][2]uint64{}
	m.dma = [5]uint64{}
	m.Model.Reset()
}

func (m *membership) copyDMA() error {
	if m.dma[3] == 2 {
		// Exercise the real frontend's thread check without touching memory if
		// that check regresses. A zero-length call must still reject a worker.
		result := make(chan error, 1)
		go func() { result <- m.memory.Read(0, nil) }()
		if err := <-result; !errors.Is(err, native.ErrDMAUnavailable) {
			if err != nil {
				return err
			}
			return errors.New("frontend allowed DMA from a Go worker")
		}
		return nil
	}
	if m.dma[3] != 1 {
		return errors.New("unknown fixture DMA command")
	}
	if m.dma[2] == 0 || m.dma[2] > device.MaxDMATransfer {
		return errors.New("fixture DMA length must be between 1 byte and 1 MiB")
	}
	buffer := make([]byte, m.dma[2])
	if err := m.memory.Read(m.dma[0], buffer); err != nil {
		return err
	}
	return m.memory.Write(m.dma[1], buffer)
}

func setup(s *native.Setup) error {
	doorbell, err := model.New(s.Port(), s.Host(), s.Peers(), s.VMD())
	if err != nil {
		return err
	}
	var sizes []uint64
	identity := device.PCIIdentity{VendorID: 0x1234}
	switch s.Port() {
	case "host":
		sizes = []uint64{4096}
		identity.DeviceID, identity.ClassID, identity.Revision = 0x11f1, 0x0880, 1
	case "dpu":
		sizes = []uint64{8192, 4096}
		identity.DeviceID, identity.ClassID, identity.Revision = 0x11f2, 0x0200, 2
	case "server":
		sizes = []uint64{4096, 8192, 16384, 32768, 65536, 131072}
		identity.DeviceID, identity.ClassID, identity.Revision = 0x11f3, 0xff00, 3
	default:
		return fmt.Errorf("unknown fixture port %q", s.Port())
	}
	m := &membership{Model: doorbell, peers: s.Peers(), sizes: sizes}
	if s.Port() != "server" {
		if err := s.EnableDMA(); err != nil {
			return err
		}
		m.memory, err = s.Host().Memory()
		if err != nil {
			return err
		}
	} else if err := s.OnAttach(func() error {
		// Metadata generation supplies an inert capability to all ports; verify
		// the server's lack of DMA only against the actual runtime grant.
		if _, err := s.Host().Memory(); !errors.Is(err, native.ErrDMADisabled) {
			return errors.Join(errors.New("server DMA opt-in violated"), err)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := s.PCI(identity); err != nil {
		return err
	}
	for bar := uint32(0); int(bar) < len(sizes); bar++ {
		if err := s.BAR(sizes[bar],
			func(offset uint64, size uint32) uint64 { return m.Read(bar, offset, size) },
			func(offset, value uint64, size uint32) { m.Write(bar, offset, value, size) }); err != nil {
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
	if err := native.RegisterSetup("membership", []string{"host", "dpu", "server"}, setup); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
