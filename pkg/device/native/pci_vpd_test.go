// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestPCIVPDDeclarationDiagnostics(t *testing.T) {
	read := func(uint32) uint32 { return 0 }
	const message = "device PCI VPD requires one declaration of 4 bytes to 32 KiB in whole dwords and a read handler"
	for _, size := range []uint32{0, 1, 3, 5, 32769, ^uint32(0)} {
		s := &Setup{}
		if err := s.PCIVPD(size, read); err == nil || err.Error() != message {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	s := &Setup{}
	if err := s.PCIVPD(4, nil); err == nil || err.Error() != message {
		t.Fatalf("missing reader: %v", err)
	}
	if err := s.PCIVPD(32768, read); err != nil {
		t.Fatal(err)
	}
	if err := s.PCIVPD(4, read); err == nil || err.Error() != message {
		t.Fatalf("duplicate: %v", err)
	}
}

func TestPCIVPDBoundsResetAndLifetime(t *testing.T) {
	for _, size := range []uint32{4, 256, 32768} {
		calls := 0
		m, err := configure("left", metadataPeers{}, func(s *Setup) error {
			if err := basicSetup(s); err != nil {
				return err
			}
			if err := s.PCIVPD(size, func(offset uint32) uint32 { calls++; return 0x12340000 | offset }); err != nil {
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
		if m.description().PCIVPDBytes != size {
			t.Fatal("VPD absent from descriptor")
		}
		if err := m.PCIVPD(4, nil); err == nil || err.Error() != "device setup is sealed" {
			t.Fatalf("late declaration: %v", err)
		}
		for _, offset := range []uint32{0, size - 4} {
			if got := m.ReadPCIVPD(offset); got != 0x12340000|offset {
				t.Fatalf("size %d offset %d: %#x", size, offset, got)
			}
		}
		before := calls
		for _, offset := range []uint32{1, 2, 3, size - 1, size, ^uint32(0), ^uint32(0) - 3} {
			if got := m.ReadPCIVPD(offset); got != ^uint32(0) {
				t.Fatalf("invalid read: %#x", got)
			}
		}
		if calls != before {
			t.Fatal("invalid read reached model")
		}
		m.Reset()
		if got := m.ReadPCIVPD(0); got != 0x12340000 {
			t.Fatalf("reset changed identity: %#x", got)
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		before = calls
		if got := m.ReadPCIVPD(0); got != ^uint32(0) || calls != before {
			t.Fatalf("closed read reached model: %#x", got)
		}
	}
	if got := (&attachedModel{Setup: &Setup{}}).ReadPCIVPD(0); got != ^uint32(0) {
		t.Fatalf("undeclared VPD: %#x", got)
	}
}
