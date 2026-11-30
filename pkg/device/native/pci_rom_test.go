// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestPCIOptionROMReadOnlyCopyBoundsAndLifetime(t *testing.T) {
	image := make([]byte, 1536)
	image[0], image[1], image[1535] = 0x55, 0xaa, 0x42
	m, err := configure("left", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.PCIOptionROM(image); err != nil {
			return err
		}
		return s.Attach()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	image[0] = 0
	if m.description().PCIROMBytes != 2048 || m.ReadPCIROM(0, 2) != 0xaa55 || m.ReadPCIROM(1535, 2) != 0xff42 || m.ReadPCIROM(2040, 8) != ^uint64(0) {
		t.Fatal("ROM content, independent storage, or erased padding is wrong")
	}
	for _, read := range []struct {
		offset uint64
		size   uint32
	}{{2048, 1}, {2047, 2}, {^uint64(0), 8}, {0, 0}, {0, 3}, {0, 16}} {
		if m.ReadPCIROM(read.offset, read.size) != ^uint64(0) {
			t.Fatalf("accepted invalid read: %+v", read)
		}
	}
	if err := m.PCIOptionROM(image); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("late ROM declaration: %v", err)
	}
	m.Reset()
	if m.ReadPCIROM(0, 2) != 0xaa55 {
		t.Fatal("reset changed ROM")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if m.ReadPCIROM(0, 2) != ^uint64(0) {
		t.Fatal("closed ROM is accessible")
	}
}

func TestPCIOptionROMDeclarationDiagnostics(t *testing.T) {
	const message = "device PCI option ROM requires one image with a 0x55aa signature, 512-byte alignment and size from 512 bytes to 16 MiB"
	for _, n := range []int{0, 1, 511, 513, (16 << 20) + 512} {
		image := make([]byte, n)
		if n >= 2 {
			image[0], image[1] = 0x55, 0xaa
		}
		if err := (&Setup{}).PCIOptionROM(image); err == nil || err.Error() != message {
			t.Fatalf("size %d: %v", n, err)
		}
	}
	if err := (&Setup{}).PCIOptionROM(make([]byte, 512)); err == nil || err.Error() != message {
		t.Fatalf("signature: %v", err)
	}
	image := make([]byte, 512)
	image[0], image[1] = 0x55, 0xaa
	s := &Setup{}
	if err := s.PCIOptionROM(image); err != nil {
		t.Fatal(err)
	}
	if err := s.PCIOptionROM(image); err == nil || err.Error() != message {
		t.Fatalf("duplicate: %v", err)
	}
	if (&attachedModel{Setup: &Setup{}}).ReadPCIROM(0, 1) != ^uint64(0) {
		t.Fatal("undeclared ROM is accessible")
	}
}
