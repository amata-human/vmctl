// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "math/bits"

// PCIOptionROM declares an immutable PCI expansion ROM packaged with the
// device. It copies the image and pads the BAR to a power of two with erased
// bytes. Firmware discovers its drivers through the standard PCI ROM BAR;
// no guest disk, host filename or firmware-image modification is required.
func (s *Setup) PCIOptionROM(image []byte) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if len(s.pciROM) != 0 || len(image) < 512 || len(image) > 16<<20 || len(image)%512 != 0 || image[0] != 0x55 || image[1] != 0xaa {
		return setupError("device PCI option ROM requires one image with a 0x55aa signature, 512-byte alignment and size from 512 bytes to 16 MiB")
	}
	size := uint32(1) << bits.Len(uint(len(image)-1))
	s.pciROM = make([]byte, size)
	copy(s.pciROM, image)
	for i := len(image); i < len(s.pciROM); i++ {
		s.pciROM[i] = 0xff
	}
	s.layout.PCIROMBytes = size
	return nil
}

func (m *attachedModel) ReadPCIROM(offset uint64, size uint32) uint64 {
	length := uint64(len(m.pciROM))
	if m.closed || (size != 1 && size != 2 && size != 4 && size != 8) || offset >= length || uint64(size) > length-offset {
		return ^uint64(0)
	}
	var value uint64
	for i := uint32(0); i < size; i++ {
		value |= uint64(m.pciROM[offset+uint64(i)]) << (8 * i)
	}
	return value
}
