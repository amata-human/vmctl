// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

// PCIVendorCapability declares one standard PCI vendor capability, including
// its three-byte frontend-owned header. The size is 4–32 bytes in whole dwords.
// Callbacks receive relative offsets and little-endian values. Reads may
// include header bytes, which the frontend replaces; writes only reach bytes
// 3 onward. The callbacks must perform bounded work without blocking.
func (s *Setup) PCIVendorCapability(size uint32, read func(uint64, uint32) uint64, write func(uint64, uint64, uint32)) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if size < 4 || size > 32 || size%4 != 0 || read == nil || s.layout.PCIVendorBytes != 0 {
		return setupError("device PCI vendor capability requires one declaration of 4 to 32 bytes in whole dwords and a read handler")
	}
	s.layout.PCIVendorBytes, s.pciVendor = size, regionHandler{read: read, write: write}
	return nil
}

func (m *attachedModel) validPCIVendor(offset uint64, size uint32) bool {
	return !m.closed && !m.gated && (size == 1 || size == 2 || size == 4) && offset%uint64(size) == 0 &&
		offset < uint64(m.layout.PCIVendorBytes) && uint64(size) <= uint64(m.layout.PCIVendorBytes)-offset
}

func (m *attachedModel) ReadPCIVendor(offset uint64, size uint32) uint64 {
	if !m.validPCIVendor(offset, size) || m.pciVendor.read == nil {
		return 0
	}
	return m.pciVendor.read(offset, size) & (uint64(1)<<(size*8) - 1)
}

func (m *attachedModel) WritePCIVendor(offset, value uint64, size uint32) {
	if offset >= 3 && m.validPCIVendor(offset, size) && m.pciVendor.write != nil {
		m.pciVendor.write(offset, value&(uint64(1)<<(size*8)-1), size)
	}
}
