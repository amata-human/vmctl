// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestReadinessLatchesCapacityUntilReset(t *testing.T) {
	ready := false
	count := uint16(1)
	polls := 0
	m, err := configureDMA("host", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.EnableDMA(); err != nil {
			return err
		}
		if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
			return err
		}
		if err := s.SRIOV(2, 3, func(*Setup, uint16) error { return nil }); err != nil {
			return err
		}
		if err := s.OnReady(func() bool { return ready }); err != nil {
			return err
		}
		if err := s.VFCapacity(func() uint16 { polls++; return count }); err != nil {
			return err
		}
		return s.Attach()
	}, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if m.Ready() || m.VFCapacity() != 0 || polls != 0 {
		t.Fatal("capacity sampled before readiness")
	}
	if _, err := m.OpenVF(0, &testDMA{}); err == nil {
		t.Fatal("VF opened before readiness")
	}
	ready = true
	if !m.Ready() || m.VFCapacity() != 1 || polls != 1 {
		t.Fatal("capacity not latched")
	}
	ready = false
	count = 100
	if !m.Ready() || m.VFCapacity() != 1 || polls != 1 {
		t.Fatal("enumerated device changed")
	}
	if _, err := m.OpenVF(1, &testDMA{}); err == nil {
		t.Fatal("VF opened beyond latched count")
	}
	m.Reset()
	if m.Ready() || m.VFCapacity() != 0 {
		t.Fatal("reset did not reopen readiness")
	}
	ready = true
	if m.VFCapacity() != 2 || polls != 2 {
		t.Fatal("capacity not clamped to reservation")
	}
	m.Reset()
	count = 0
	if !m.Ready() || m.VFCapacity() != 0 {
		t.Fatal("zero VF capacity rejected")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if m.Ready() || m.VFCapacity() != 0 {
		t.Fatal("closed readiness")
	}
}
func TestReadinessDeclarationDiagnostics(t *testing.T) {
	s := &Setup{}
	const ready = "device readiness requires one nonnil handler"
	if err := s.OnReady(nil); err == nil || err.Error() != ready {
		t.Fatalf("missing readiness: %v", err)
	}
	if err := s.OnReady(func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	if err := s.OnReady(func() bool { return true }); err == nil || err.Error() != ready {
		t.Fatalf("duplicate readiness: %v", err)
	}
	const capacity = "device VF capacity requires SR-IOV and one nonnil handler"
	if err := s.VFCapacity(func() uint16 { return 1 }); err == nil || err.Error() != capacity {
		t.Fatalf("capacity without SR-IOV: %v", err)
	}
	if err := s.SRIOV(1, 3, func(*Setup, uint16) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.VFCapacity(nil); err == nil || err.Error() != capacity {
		t.Fatalf("nil capacity: %v", err)
	}
	if err := s.VFCapacity(func() uint16 { return 1 }); err != nil {
		t.Fatal(err)
	}
	if err := s.VFCapacity(func() uint16 { return 1 }); err == nil || err.Error() != capacity {
		t.Fatalf("duplicate capacity: %v", err)
	}
	s.sealed = true
	if err := s.OnReady(nil); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("late readiness: %v", err)
	}
	if err := s.VFCapacity(nil); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("late capacity: %v", err)
	}
}
