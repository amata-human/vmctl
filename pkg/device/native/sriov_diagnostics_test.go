// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"errors"
	"slices"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func declareVFForDiagnosticTest(s *Setup, layout device.PCIInterface) error {
	if err := s.PCI(layout.PCI); err != nil {
		return err
	}
	for _, size := range layout.BARs {
		if err := s.BAR(size, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
			return err
		}
	}
	if layout.DMA {
		if err := s.EnableDMA(); err != nil {
			return err
		}
	}
	if layout.MSIXVectors != 0 {
		if err := s.MSIX(layout.MSIXVectors, func() uint64 { return 0 }); err != nil {
			return err
		}
	} else if layout.NoINTx {
		if err := s.NoInterrupts(); err != nil {
			return err
		}
	}
	if layout.DeferredReady {
		if err := s.OnReady(func() bool { return true }); err != nil {
			return err
		}
	}
	if layout.PCIVendorBytes != 0 {
		if err := s.PCIVendorCapability(layout.PCIVendorBytes, func(uint64, uint32) uint64 { return 0 }, nil); err != nil {
			return err
		}
	}
	if layout.PCIVPDBytes != 0 {
		if err := s.PCIVPD(layout.PCIVPDBytes, func(uint32) uint32 { return 0 }); err != nil {
			return err
		}
	}
	return s.OnReset(func() {})
}

func TestVFGeometryDiagnosticsIdentifyMismatchBeforeStartingWorkers(t *testing.T) {
	cleanupFailure := errors.New("VF cleanup failed")
	for _, tc := range []struct {
		name    string
		alter   func(*device.PCIInterface)
		detail  string
		cleanup error
	}{
		{"vendor", func(p *device.PCIInterface) { p.PCI.VendorID = 0x5678 }, "PCI vendor ID: 0x1234\n  actual PCI vendor ID: 0x5678", nil},
		{"device", func(p *device.PCIInterface) { p.PCI.DeviceID = 0xabcd }, "PCI device ID: 0x0003\n  actual PCI device ID: 0xabcd", nil},
		{"class", func(p *device.PCIInterface) { p.PCI.ClassID = 0x0880 }, "PCI class ID: 0x0200\n  actual PCI class ID: 0x0880", nil},
		{"revision", func(p *device.PCIInterface) { p.PCI.Revision = 0xff }, "PCI revision: 0x01\n  actual PCI revision: 0xff", nil},
		{"missing BAR", func(p *device.PCIInterface) { p.BARs = p.BARs[:1] }, "BAR count: 2\n  actual BAR count: 1", nil},
		{"extra BAR", func(p *device.PCIInterface) { p.BARs = append(p.BARs, 4096) }, "BAR count: 2\n  actual BAR count: 3", nil},
		{"BAR0 size", func(p *device.PCIInterface) { p.BARs[0] = 8192 }, "BAR0 size: 4096 bytes\n  actual BAR0 size: 8192 bytes", nil},
		{"BAR1 size", func(p *device.PCIInterface) { p.BARs[1] = 16384 }, "BAR1 size: 8192 bytes\n  actual BAR1 size: 16384 bytes", nil},
		{"DMA", func(p *device.PCIInterface) { p.DMA = false }, "DMA: enabled\n  actual DMA: disabled", nil},
		{"INTx", func(p *device.PCIInterface) { p.NoINTx, p.MSIXVectors = false, 0 }, "INTx: disabled\n  actual INTx: enabled", nil},
		{"MSI-X", func(p *device.PCIInterface) { p.MSIXVectors = 1 }, "MSI-X vector count: 2\n  actual MSI-X vector count: 1", nil},
		{"readiness", func(p *device.PCIInterface) { p.DeferredReady = true }, "deferred readiness: disabled\n  actual deferred readiness: enabled", nil},
		{"nested SR-IOV", func(p *device.PCIInterface) { p.SRIOV = &device.SRIOV{TotalVFs: 1, DeviceID: 4} }, "nested SR-IOV: disabled\n  actual nested SR-IOV: enabled", nil},
		{"vendor capability", func(p *device.PCIInterface) { p.PCIVendorBytes = 4 }, "PCI vendor capability size: 0 bytes\n  actual PCI vendor capability size: 4 bytes", nil},
		{"VPD", func(p *device.PCIInterface) { p.PCIVPDBytes = 4 }, "PCI VPD size: 0 bytes\n  actual PCI VPD size: 4 bytes", nil},
		{"cleanup failure", func(p *device.PCIInterface) { p.BARs[0] = 8192 }, "BAR0 size: 4096 bytes\n  actual BAR0 size: 8192 bytes", cleanupFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expected := device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x1234, DeviceID: 3, ClassID: 0x0200, Revision: 1},
				BARs: []uint64{4096, 8192}, DMA: true, NoINTx: true, MSIXVectors: 2}
			actual := expected
			actual.BARs = slices.Clone(expected.BARs)
			tc.alter(&actual)
			started, closed := 0, 0
			closeErr := tc.cleanup
			var seenIndex uint16
			pf, err := configureDMA("host", metadataPeers{}, func(s *Setup) error {
				parent := expected
				parent.PCI.DeviceID = 0x11f0
				parent.DeferredReady, parent.PCIVendorBytes, parent.PCIVPDBytes = true, 4, 4
				if err := declareVFForDiagnosticTest(s, parent); err != nil {
					return err
				}
				if err := s.SRIOV(3, 3, func(vf *Setup, index uint16) error {
					seenIndex = index
					if err := declareVFForDiagnosticTest(vf, actual); err != nil {
						return err
					}
					if actual.SRIOV != nil {
						if err := vf.SRIOV(actual.SRIOV.TotalVFs, actual.SRIOV.DeviceID, func(*Setup, uint16) error { return nil }); err != nil {
							return err
						}
					}
					if err := vf.OnAttach(func() error { started++; return nil }); err != nil {
						return err
					}
					if err := vf.OnClose(func() error { closed++; return closeErr }); err != nil {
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
			vf, err := pf.OpenVF(2, &testDMA{})
			if vf != nil || err == nil || !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
				t.Fatalf("mismatched VF: model=%v, error=%v", vf, err)
			}
			want := "device virtual function does not match its declared hardware geometry\n  port: host\n  VF index: 2\n  expected " + tc.detail +
				"\n  hint: update the VF setup to use the expected value"
			if tc.cleanup != nil {
				want += "\n" + tc.cleanup.Error()
				if !errors.Is(err, tc.cleanup) {
					t.Fatalf("cleanup cause lost: %v", err)
				}
			}
			if err.Error() != want {
				t.Errorf("diagnostic = %q, want %q", err.Error(), want)
			}
			if seenIndex != 2 || started != 0 || closed != 1 {
				t.Fatalf("rejected VF lifetime: index=%d, starts=%d, closes=%d", seenIndex, started, closed)
			}
			actual, closeErr = expected, nil
			if _, err := pf.OpenVF(2, &testDMA{}); err != nil {
				t.Fatalf("corrected VF was rejected: %v", err)
			}
			if started != 1 {
				t.Fatalf("corrected VF starts=%d, want 1", started)
			}
		})
	}
}
