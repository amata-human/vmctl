// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

// PCIVPD declares read-only PCI Vital Product Data, from 4 bytes to 32 KiB in
// whole dwords. The frontend owns the capability registers and completion
// protocol. The handler supplies little-endian dwords at aligned data offsets;
// it must perform bounded work without blocking or DMA. Prepare an in-memory
// snapshot before OnReady succeeds when identity comes from VMD or a peer.
// The model owns VPD record encoding, including the end tag and any checksum.
// VPD is a PF capability; virtual functions do not inherit it.
func (s *Setup) PCIVPD(size uint32, read func(uint32) uint32) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if size < 4 || size > 32768 || size%4 != 0 || read == nil || s.layout.PCIVPDBytes != 0 {
		return setupError("device PCI VPD requires one declaration of 4 bytes to 32 KiB in whole dwords and a read handler")
	}
	s.layout.PCIVPDBytes, s.pciVPD = size, read
	return nil
}

func (m *attachedModel) ReadPCIVPD(offset uint32) uint32 {
	if m.closed || m.pciVPD == nil || offset%4 != 0 || offset >= m.layout.PCIVPDBytes {
		return ^uint32(0)
	}
	return m.pciVPD(offset)
}
