// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestPCIVendorAccessBoundsHeaderAndLifetime(t *testing.T) {
	var declared *Setup
	var value uint64
	calls := 0
	m, err := configure("left", metadataPeers{}, func(s *Setup) error {
		declared = s
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.PCIVendorCapability(24, func(uint64, uint32) uint64 { calls++; return value }, func(_ uint64, v uint64, _ uint32) { calls++; value = v }); err != nil {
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
	if m.description().PCIVendorBytes != 24 {
		t.Fatal("capability absent from descriptor")
	}
	if err := declared.PCIVendorCapability(24, nil, nil); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("late declaration: %v", err)
	}
	m.WritePCIVendor(4, 0x123456789, 4)
	if got := m.ReadPCIVendor(4, 4); got != 0x23456789 {
		t.Fatalf("write truncation: %#x", got)
	}
	if got := m.ReadPCIVendor(3, 1); got != 0x89 {
		t.Fatalf("read truncation: %#x", got)
	}
	before := calls
	for _, access := range []struct {
		o uint64
		n uint32
	}{{24, 4}, {^uint64(0), 4}, {22, 4}, {4, 8}, {4, 0}, {5, 2}} {
		m.WritePCIVendor(access.o, 99, access.n)
		if got := m.ReadPCIVendor(access.o, access.n); got != 0 {
			t.Fatalf("invalid read: %#x", got)
		}
	}
	m.WritePCIVendor(0, 0, 4)
	m.WritePCIVendor(2, 0, 2)
	if calls != before {
		t.Fatal("invalid access or header write reached model")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m.WritePCIVendor(4, 99, 4)
	if m.ReadPCIVendor(4, 4) != 0 || calls != before {
		t.Fatal("closed access reached model")
	}
}

func TestPCIVendorDeclarationDiagnostics(t *testing.T) {
	read := func(uint64, uint32) uint64 { return 0 }
	const message = "device PCI vendor capability requires one declaration of 4 to 32 bytes in whole dwords and a read handler"
	for _, size := range []uint32{0, 3, 5, 33, 64} {
		s := &Setup{}
		if err := s.PCIVendorCapability(size, read, nil); err == nil || err.Error() != message {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	s := &Setup{}
	if err := s.PCIVendorCapability(24, nil, nil); err == nil || err.Error() != message {
		t.Fatalf("missing reader: %v", err)
	}
	if err := s.PCIVendorCapability(24, read, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.PCIVendorCapability(24, read, nil); err == nil || err.Error() != message {
		t.Fatalf("duplicate: %v", err)
	}
}
