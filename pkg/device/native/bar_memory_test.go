// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"github.com/NVIDIA/vmctl/pkg/device"
	"testing"
)

func TestBARMemoryFallbackWritesResetAndClose(t *testing.T) {
	var register *BARRegister32
	var writes int
	m, err := configure("left", metadataPeers{}, func(s *Setup) error {
		if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
			return err
		}
		if err := s.BAR(8192, func(uint64, uint32) uint64 { return 42 }, func(offset, value uint64, size uint32) {
			writes++
			if offset == 4096 && size == 4 {
				register.Store(uint32(value) + 1)
			}
		}); err != nil {
			return err
		}
		memory, err := s.BARReadMemory(0, 4096, 4096)
		if err != nil {
			return err
		}
		register, err = memory.Register32(0, 0x12345678)
		if err != nil {
			return err
		}
		if err := s.OnReset(func() { register.Store(7) }); err != nil {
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
	if m.Read(0, 0, 4) != 42 || m.Read(0, 4096, 4) != 0x12345678 || m.Read(0, 4097, 1) != 0x56 || m.Read(0, 4096, 8) != 0x12345678 {
		t.Fatal("fallback content or byte order")
	}
	m.Write(0, 4100, 55, 4)
	if writes != 1 || m.Read(0, 4100, 4) != 0 {
		t.Fatal("guest store changed read aperture")
	}
	m.Write(0, 4096, 55, 4)
	if writes != 2 || m.Read(0, 4096, 4) != 56 {
		t.Fatal("callback lost original BAR offset or register update")
	}
	m.Reset()
	if m.Read(0, 4096, 4) != 7 {
		t.Fatal("reset did not update memory")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	register.Store(99)
	if register.memory.read(0, 4) != 7 || m.Read(0, 4096, 4) != 0 {
		t.Fatal("closed register remained writable")
	}
}

func TestBARMemoryValidation(t *testing.T) {
	s := &Setup{}
	if err := s.BAR(8192, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
		t.Fatal(err)
	}
	for _, v := range [][3]uint64{{1, 0, 4096}, {0, 1, 4096}, {0, 0, 0}, {0, 0, 4095}, {0, 4096, 8192}, {0, ^uint64(0) - 4095, 4096}} {
		if _, err := s.BARReadMemory(uint32(v[0]), v[1], v[2]); err == nil || err.Error() != "device BAR read memory requires a 4 KiB aligned range inside a declared BAR" {
			t.Fatalf("range %v: %v", v, err)
		}
	}
	memory, err := s.BARReadMemory(0, 0, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BARReadMemory(0, 0, 8192); err == nil || err.Error() != "device BAR read memory ranges must not overlap" {
		t.Fatal(err)
	}
	for _, offset := range []uint64{1, 4096, ^uint64(0)} {
		if _, err := memory.Register32(offset, 0); err == nil || err.Error() != "device BAR register requires an aligned 32-bit offset inside its read memory" {
			t.Fatal(err)
		}
	}
	s.sealed = true
	if _, err := s.BARReadMemory(0, 4096, 4096); err == nil || err.Error() != "device setup is sealed" {
		t.Fatal(err)
	}
}
