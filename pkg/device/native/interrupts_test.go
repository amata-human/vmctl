// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestNoInterruptsDescriptorAndRuntime(t *testing.T) {
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		// Unlike MSI-X, no-interrupt devices can use all six model BARs.
		for range 5 {
			if err := s.BAR(4096, func(uint64, uint32) uint64 { return 7 }, nil); err != nil {
				return err
			}
		}
		if err := s.NoInterrupts(); err != nil {
			return err
		}
		return s.Attach()
	})
	var output bytes.Buffer
	if err := WriteDescriptor(&output); err != nil {
		t.Fatal(err)
	}
	var descriptor domain.DeviceDescriptor
	if err := json.Unmarshal(output.Bytes(), &descriptor); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"left", "right"} {
		endpoint := descriptor.Ports[port]
		if !endpoint.NoINTx || endpoint.MSIXVectors != 0 || len(endpoint.BARs) != 6 {
			t.Fatalf("no-interrupt descriptor: %+v", endpoint)
		}
		m, err := registration.definition.openDMA(port, metadataPeers{}, &endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		attached := m.(*attachedModel)
		t.Cleanup(func() {
			if err := attached.Close(); err != nil {
				t.Error(err)
			}
		})
		attached.Reset()
		if attached.IRQ() || attached.MSIXPending() != 0 || attached.Read(5, 0, 8) != 7 {
			t.Fatal("no-interrupt device changed callback behavior")
		}
		if err := attached.NoInterrupts(); err == nil || err.Error() != "device setup is sealed" {
			t.Fatalf("late no-interrupt declaration: %v", err)
		}
	}
}

func TestNoInterruptsConflicts(t *testing.T) {
	const conflict = "device no-interrupt declaration is mutually exclusive with INTx and MSI-X"
	for _, tc := range []struct {
		name string
		add  func(*Setup) error
	}{
		{"INTx", func(s *Setup) error { return s.INTx(func() bool { return false }) }},
		{"MSI-X", func(s *Setup) error { return s.MSIX(1, func() uint64 { return 0 }) }},
	} {
		for _, noneFirst := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: " first", true: " after none"}[noneFirst], func(t *testing.T) {
				s := &Setup{}
				first, second := tc.add, (*Setup).NoInterrupts
				if noneFirst {
					first, second = second, first
				}
				if err := first(s); err != nil {
					t.Fatal(err)
				}
				if err := second(s); err == nil || err.Error() != conflict {
					t.Fatalf("conflicting interrupt declarations: %v", err)
				}
			})
		}
	}
	s := &Setup{}
	if err := s.NoInterrupts(); err != nil {
		t.Fatal(err)
	}
	if err := s.NoInterrupts(); err == nil || err.Error() != "device setup accepts exactly one no-interrupt declaration" {
		t.Fatalf("duplicate no-interrupt declaration: %v", err)
	}
}

func TestOmittedInterruptDeclarationRetainsINTxDefault(t *testing.T) {
	m, err := configure("left", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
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
	if m.description().NoINTx || m.description().MSIXVectors != 0 || m.IRQ() {
		t.Fatal("omitted interrupt declaration changed the INTx default")
	}
}
