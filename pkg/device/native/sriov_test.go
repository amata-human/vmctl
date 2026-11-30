// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestSRIOVFunctionsHaveIndependentDMAAndLifetimes(t *testing.T) {
	memories := map[uint16]device.Memory{}
	closed := map[uint16]int{}
	configureFunction := func(s *Setup, index, id uint16) error {
		if err := s.EnableDMA(); err != nil {
			return err
		}
		memory, err := s.Host().Memory()
		if err != nil {
			return err
		}
		memories[index] = memory
		if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: id}); err != nil {
			return err
		}
		var value uint64
		if err := s.BAR(4096, func(uint64, uint32) uint64 { return value }, func(_ uint64, v uint64, _ uint32) { value = v }); err != nil {
			return err
		}
		if err := s.MSIX(2, func() uint64 { return value }); err != nil {
			return err
		}
		if err := s.OnReset(func() { value = 0 }); err != nil {
			return err
		}
		return s.OnClose(func() error { closed[index]++; return nil })
	}
	var declaration *Setup
	pfMemory := &testDMA{}
	pf, err := configureDMA("host", metadataPeers{}, func(s *Setup) error {
		declaration = s
		if err := s.PCIVPD(256, func(uint32) uint32 { return 0 }); err != nil {
			return err
		}
		if err := s.PCIVendorCapability(24, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
			return err
		}
		if err := configureFunction(s, 99, 2); err != nil {
			return err
		}
		if err := s.SRIOV(2, 3, func(vf *Setup, index uint16) error {
			if err := configureFunction(vf, index, 3); err != nil {
				return err
			}
			return vf.Attach()
		}); err != nil {
			return err
		}
		return s.Attach()
	}, pfMemory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pf.Close(); err != nil {
			t.Error(err)
		}
	})
	if len(memories) != 1 {
		t.Fatal("declaration eagerly created a VF")
	}
	if err := declaration.SRIOV(2, 3, nil); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("late SR-IOV: %v", err)
	}
	description := pf.description()
	description.SRIOV.TotalVFs = 255
	if pf.description().SRIOV.TotalVFs != 2 {
		t.Fatal("description aliases parent")
	}
	firstDMA, secondDMA := &testDMA{}, &testDMA{}
	first, err := pf.OpenVF(0, firstDMA)
	if err != nil {
		t.Fatal(err)
	}
	second, err := pf.OpenVF(1, secondDMA)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []uint16{0, 2, 65535} {
		if _, err := pf.OpenVF(index, &testDMA{}); err == nil || err.Error() != "device virtual function is unavailable or already open" {
			t.Fatalf("duplicate/out-of-range VF: %v", err)
		}
	}
	first.Write(0, 0, 3, 8)
	if first.Read(0, 0, 8) != 3 || second.Read(0, 0, 8) != 0 || pf.Read(0, 0, 8) != 0 {
		t.Fatal("VF register state leaked")
	}
	if err := memories[0].Read(0, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if firstDMA.calls != 1 || secondDMA.calls != 0 || pfMemory.calls != 0 {
		t.Fatal("VF DMA used a different function")
	}
	if err := first.(*attachedModel).Close(); err != nil {
		t.Fatal(err)
	}
	if err := memories[0].Read(0, make([]byte, 1)); !errors.Is(err, ErrDMAUnavailable) {
		t.Fatalf("closed VF DMA: %v", err)
	}
	replacement, err := pf.OpenVF(0, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Read(0, 0, 8) != 0 || closed[1] != 0 || closed[99] != 0 {
		t.Fatal("VF recreation affected siblings")
	}
	if err := pf.Close(); err != nil {
		t.Fatal(err)
	}
	if closed[0] != 2 || closed[1] != 1 || closed[99] != 1 {
		t.Fatalf("close counts: %v", closed)
	}
	if _, err := pf.OpenVF(0, &testDMA{}); err == nil {
		t.Fatal("reopened VF of closed PF")
	}
}

func TestSRIOVRejectsMismatchedVFAndClosesIt(t *testing.T) {
	closes := 0
	pf, err := configureDMA("host", metadataPeers{}, func(s *Setup) error {
		if err := s.EnableDMA(); err != nil {
			return err
		}
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
			return err
		}
		if err := s.SRIOV(1, 3, func(vf *Setup, _ uint16) error {
			if err := basicSetup(vf); err != nil {
				return err
			}
			if err := vf.OnClose(func() error { closes++; return nil }); err != nil {
				return err
			}
			return vf.Attach()
		}); err != nil {
			return err
		}
		return s.Attach()
	}, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pf.Close(); err != nil {
			t.Error(err)
		}
	})
	const want = "device virtual function does not match its declared hardware geometry\n  port: host\n  VF index: 0\n  expected PCI device ID: 0x0003\n  actual PCI device ID: 0x11f0\n  hint: update the VF setup to use the expected value"
	if _, err := pf.OpenVF(0, &testDMA{}); err == nil || err.Error() != want {
		t.Fatalf("mismatch: %v", err)
	}
	if closes != 1 || len(pf.children) != 0 {
		t.Fatal("failed VF leaked")
	}
}

func TestInvalidSRIOVDeclarationsHaveStableDiagnostics(t *testing.T) {
	setup := func(*Setup, uint16) error { return nil }
	for _, tc := range []struct {
		total, id uint16
		handler   func(*Setup, uint16) error
	}{
		{0, 3, setup}, {256, 3, setup}, {1, 0, setup}, {1, 3, nil},
	} {
		s := &Setup{}
		if err := s.SRIOV(tc.total, tc.id, tc.handler); err == nil || err.Error() != "device SR-IOV requires one declaration of 1 to 255 VFs, a device ID and a setup handler" {
			t.Fatalf("declaration: %v", err)
		}
	}
	s := &Setup{}
	if err := s.SRIOV(1, 3, setup); err != nil {
		t.Fatal(err)
	}
	if err := s.SRIOV(1, 3, setup); err == nil || err.Error() != "device SR-IOV requires one declaration of 1 to 255 VFs, a device ID and a setup handler" {
		t.Fatalf("duplicate: %v", err)
	}
}

type brokenVFFactory struct {
	device.Model
	retained device.Memory
	cause    error
}

func (f *brokenVFFactory) OpenVF(_ uint16, memory device.Memory) (device.Model, error) {
	f.retained = memory
	return nil, f.cause
}
func TestVFFactoryFailureRevokesDMA(t *testing.T) {
	cause := errors.New("factory failed")
	for _, failure := range []error{nil, cause} {
		factory := &brokenVFFactory{cause: failure}
		parent := &deviceInstance{Instance: &devicecore.Instance{Model: factory}, memory: &dmaAccess{}}
		child, err := openVF(parent, 0, &testDMA{})
		if child != nil || err == nil {
			t.Fatal("invalid VF accepted")
		}
		if failure != nil && !errors.Is(err, cause) {
			t.Fatalf("cause lost: %v", err)
		}
		if failure == nil && err.Error() != "native device VF factory returned no model" {
			t.Fatalf("nil model: %v", err)
		}
		if err := factory.retained.Read(0, nil); !errors.Is(err, ErrDMAUnavailable) {
			t.Fatalf("failed VF retained DMA: %v", err)
		}
	}
}

func TestVFWorkersStartAfterValidationAndStopBeforePF(t *testing.T) {
	failStart := false
	cause := errors.New("VF worker failed")
	started, stopped := 0, 0
	var retained device.Memory
	function := func(s *Setup, id uint16) error {
		if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: id}); err != nil {
			return err
		}
		if err := s.EnableDMA(); err != nil {
			return err
		}
		if err := s.BAR(4096, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
			return err
		}
		if err := s.MSIX(2, func() uint64 { return 0 }); err != nil {
			return err
		}
		return s.OnReset(func() {})
	}
	pf, err := configureDMA("host", metadataPeers{}, func(s *Setup) error {
		if err := function(s, 2); err != nil {
			return err
		}
		if err := s.SRIOV(1, 3, func(vf *Setup, _ uint16) error {
			if err := function(vf, 3); err != nil {
				return err
			}
			memory, err := vf.Host().Memory()
			if err != nil {
				return err
			}
			retained = memory
			var done chan error
			if err := vf.OnClose(func() error {
				if done == nil {
					return nil
				}
				stopped++
				return <-done
			}); err != nil {
				return err
			}
			if err := vf.OnAttach(func() error {
				started++
				done = make(chan error, 1)
				go func() { done <- nil }()
				if failStart {
					return cause
				}
				return nil
			}); err != nil {
				return err
			}
			return vf.Attach()
		}); err != nil {
			return err
		}
		if err := s.OnClose(func() error {
			if stopped != started {
				return errors.New("PF closed before VF workers")
			}
			return nil
		}); err != nil {
			return err
		}
		return s.Attach()
	}, &testDMA{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pf.Close(); err != nil {
			t.Error(err)
		}
	})
	failStart = true
	if _, err := pf.OpenVF(0, &testDMA{}); !errors.Is(err, cause) {
		t.Fatalf("start failure: %v", err)
	}
	if started != 1 || stopped != 1 || len(pf.children) != 0 {
		t.Fatal("failed VF leaked")
	}
	if err := retained.Read(0, nil); !errors.Is(err, ErrDMAUnavailable) {
		t.Fatalf("failed VF DMA remains: %v", err)
	}
	failStart = false
	if _, err := pf.OpenVF(0, &testDMA{}); err != nil {
		t.Fatal(err)
	}
	if err := pf.Close(); err != nil {
		t.Fatal(err)
	}
	if started != 2 || stopped != 2 {
		t.Fatal("worker not joined")
	}
}
