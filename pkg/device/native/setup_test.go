// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func basicSetup(s *Setup) error {
	if err := s.PCI(device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}); err != nil {
		return err
	}
	if err := s.BAR(4096, func(uint64, uint32) uint64 { return 42 }, nil); err != nil {
		return err
	}
	return s.OnReset(func() {})
}

func registerTestSetup(t *testing.T, setup SetupFunc) {
	t.Helper()
	if err := RegisterSetup("test", []string{"left", "right"}, setup); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		registration.Lock()
		registration.definition = nil
		registration.Unlock()
	})
}

func TestThreePortSetupDescriptor(t *testing.T) {
	ports := []string{"host", "dpu", "server"}
	if err := RegisterSetup("triple", ports, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		return s.Attach()
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		registration.Lock()
		registration.definition = nil
		registration.Unlock()
	})
	var out bytes.Buffer
	if err := WriteDescriptor(&out); err != nil {
		t.Fatal(err)
	}
	var d domain.DeviceDescriptor
	if err := json.Unmarshal(out.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Ports) != len(ports) {
		t.Fatalf("descriptor = %s", out.Bytes())
	}
	for _, port := range ports {
		endpoint, ok := d.Ports[port]
		if !ok || endpoint.PCI.VendorID != 0x1234 || len(endpoint.BARs) != 1 {
			t.Fatalf("interface %s: %+v", port, endpoint)
		}
	}

}

func TestAttachFreezesSetupAndDispatchesIndependentInstances(t *testing.T) {
	var escaped []*Setup
	closed := 0
	setup := func(s *Setup) error {
		escaped = append(escaped, s)
		var values [2]uint64
		if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: 2}); err != nil {
			return err
		}
		for i := range values {
			if err := s.BAR(4096, func(uint64, uint32) uint64 { return values[i] }, func(_ uint64, value uint64, _ uint32) { values[i] = value }); err != nil {
				return err
			}
		}
		if err := s.INTx(func() bool { return values[1] != 0 }); err != nil {
			return err
		}
		if err := s.OnReset(func() { values = [2]uint64{} }); err != nil {
			return err
		}
		if err := s.OnClose(func() error { closed++; return nil }); err != nil {
			return err
		}
		return s.Attach()
	}
	a, err := configure("left", metadataPeers{}, setup)
	if err != nil {
		t.Fatal(err)
	}
	b, err := configure("right", metadataPeers{}, setup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(a.Close(), b.Close()); err != nil {
			t.Error(err)
		}
	})
	a.Write(1, 0, 99, 8)
	if a.Read(1, 0, 8) != 99 || a.Read(0, 0, 8) != 0 || b.Read(1, 0, 8) != 0 || !a.IRQ() || b.IRQ() {
		t.Fatal("dispatch aliased regions, instances or interrupts")
	}
	for _, mutate := range []func() error{
		escaped[0].Attach,
		func() error { return escaped[0].PCI(device.PCIIdentity{}) },
		func() error { return escaped[0].BAR(4096, nil, nil) },
		func() error { return escaped[0].INTx(nil) },
		func() error { return escaped[0].OnReset(nil) },
		func() error { return escaped[0].OnClose(nil) },
	} {
		if err := mutate(); err == nil || err.Error() != "device setup is sealed" {
			t.Fatalf("mutation after attach: %v", err)
		}
	}
	for _, access := range []struct {
		region uint32
		offset uint64
		size   uint32
	}{{2, 0, 8}, {1, 4095, 8}, {1, ^uint64(0), 8}, {1, 0, 3}, {1, 0, 0}} {
		a.Write(access.region, access.offset, 123, access.size)
		if a.Read(access.region, access.offset, access.size) != 0 {
			t.Fatal("invalid access reached a callback")
		}
	}
	if a.Read(1, 0, 8) != 99 {
		t.Fatal("invalid write reached a callback")
	}
	layout := a.description()
	layout.BARs[0], layout.PCI.VendorID = 8192, 3
	if a.description().BARs[0] != 4096 || a.description().PCI.VendorID != 1 {
		t.Fatal("descriptor snapshot mutated attached layout")
	}
	a.Reset()
	if a.IRQ() || a.Read(1, 0, 8) != 0 {
		t.Fatal("reset did not reach model")
	}
	if err := errors.Join(a.Close(), a.Close(), b.Close()); err != nil {
		t.Fatal(err)
	}
	if closed != 2 {
		t.Fatalf("close count = %d", closed)
	}
	a.Write(1, 0, 1, 8)
	if a.IRQ() || a.Read(1, 0, 8) != 0 {
		t.Fatal("closed model still dispatches")
	}
}

func TestSetupFailureRequiresAttachAndPreservesCleanupErrors(t *testing.T) {
	closed := 0
	_, err := configure("left", metadataPeers{}, func(s *Setup) error {
		if err := s.OnClose(func() error { closed++; return nil }); err != nil {
			return err
		}
		return basicSetup(s)
	})
	if err == nil || err.Error() != "device setup returned without calling Attach" || closed != 1 {
		t.Fatalf("missing Attach: %v, closed=%d", err, closed)
	}
	setupErr, closeErr := errors.New("setup failure"), errors.New("cleanup failure")
	_, err = configure("left", metadataPeers{}, func(s *Setup) error {
		if err := s.OnClose(func() error { return closeErr }); err != nil {
			return err
		}
		return setupErr
	})
	if !errors.Is(err, setupErr) || !errors.Is(err, closeErr) {
		t.Fatalf("lost errors: %v", err)
	}
	_, err = configure("left", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.OnClose(func() error { closed++; return nil }); err != nil {
			return err
		}
		if err := s.Attach(); err != nil {
			return err
		}
		return setupErr
	})
	if !errors.Is(err, setupErr) || closed != 2 {
		t.Fatalf("failure after attach: %v closed=%d", err, closed)
	}
}

func TestDescriptorCleanupFailureDoesNotPublishMetadata(t *testing.T) {
	cause := errors.New("cleanup failed")
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.OnClose(func() error { return cause }); err != nil {
			return err
		}
		return s.Attach()
	})
	var output bytes.Buffer
	err := WriteDescriptor(&output)
	if !errors.Is(err, cause) || err.Error() != "native device metadata cleanup failed\n  system error: cleanup failed" || output.Len() != 0 {
		t.Fatalf("metadata after failed cleanup: %q, %v", output.String(), err)
	}
}

func TestSetupDiagnostics(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		run        func(*Setup) error
	}{
		{"no bus", "device PCI interface requires nonzero vendor/device IDs and one to six memory BARs", (*Setup).Attach},
		{"bad identity", "device PCI identity requires nonzero vendor and device IDs", func(s *Setup) error { return s.PCI(device.PCIIdentity{}) }},
		{"duplicate bus", "device setup must select exactly one bus", func(s *Setup) error {
			if err := basicSetup(s); err != nil {
				return err
			}
			return s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: 2})
		}},
		{"bad size", "device memory region requires a power-of-two size from 4 KiB to 1 GiB", func(s *Setup) error { return s.BAR(4097, nil, nil) }},
		{"no handlers", "device memory region requires a read or write handler", func(s *Setup) error { return s.BAR(4096, nil, nil) }},
		{"too many regions", "device PCI setup supports at most six memory regions", func(s *Setup) error {
			for range 7 {
				if err := s.BAR(4096, nil, func(uint64, uint64, uint32) {}); err != nil {
					return err
				}
			}
			return nil
		}},
		{"nil irq", "device interrupt requires a level handler", func(s *Setup) error { return s.INTx(nil) }},
		{"too many irqs", "device PCI setup supports at most one interrupt", func(s *Setup) error {
			if err := s.INTx(func() bool { return false }); err != nil {
				return err
			}
			return s.INTx(func() bool { return false })
		}},
		{"nil reset", "device setup requires exactly one reset handler", func(s *Setup) error { return s.OnReset(nil) }},
		{"missing reset", "device setup requires exactly one reset handler", func(s *Setup) error {
			if err := s.PCI(device.PCIIdentity{VendorID: 1, DeviceID: 2}); err != nil {
				return err
			}
			if err := s.BAR(4096, nil, func(uint64, uint64, uint32) {}); err != nil {
				return err
			}
			return s.Attach()
		}},
		{"duplicate reset", "device setup requires exactly one reset handler", func(s *Setup) error {
			if err := basicSetup(s); err != nil {
				return err
			}
			return s.OnReset(func() {})
		}},
		{"nil close", "device setup accepts exactly one nonnil close handler", func(s *Setup) error { return s.OnClose(nil) }},
		{"duplicate close", "device setup accepts exactly one nonnil close handler", func(s *Setup) error {
			if err := s.OnClose(func() error { return nil }); err != nil {
				return err
			}
			return s.OnClose(func() error { return nil })
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.run(&Setup{port: "left", layout: device.PCIInterface{}})
			if err == nil || err.Error() != tt.want {
				t.Fatalf("error=%v; want %s", err, tt.want)
			}
		})
	}
}

func TestGeneratedDescriptorMatchesRuntimeAndRejectsDrift(t *testing.T) {
	closed := 0
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.OnClose(func() error { closed++; return nil }); err != nil {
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
	if closed != 2 || descriptor.ABI != 2 || descriptor.Name != "test" || !reflect.DeepEqual(descriptor.PortNames(), []string{"left", "right"}) {
		t.Fatalf("descriptor=%+v closed=%d", descriptor, closed)
	}
	path := filepath.Join(t.TempDir(), "launch.json")
	writeConfig := func(endpoint *device.PCIInterface) {
		t.Helper()
		data, err := json.Marshal(devicecore.Configuration{Configuration: transport.Configuration{Port: "left"}, Interface: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := descriptor.Ports["left"]
	writeConfig(&endpoint)
	i, err := open(path)
	if err != nil {
		t.Fatal(err)
	}
	if i.Read(0, 0, 8) != 42 {
		t.Fatal("generated layout did not open")
	}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
	endpoint.BARs[0] *= 2
	writeConfig(&endpoint)
	_, err = open(path)
	want := "native device interface does not match its descriptor\n  device: test\n  port: left\n  hint: rebuild the device package from this source with 'vm devices build'"
	if err == nil || err.Error() != want || closed != 4 {
		t.Fatalf("drift error=%v closed=%d", err, closed)
	}
	writeConfig(nil)
	if _, err := open(path); err == nil || err.Error() != "native device setup requires its expected interface" {
		t.Fatalf("missing descriptor: %v", err)
	}
}

type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

func TestSetupRegistrationAndDescriptorFailures(t *testing.T) {
	if err := WriteDescriptor(io.Discard); err == nil || err.Error() != "native device descriptor generation requires RegisterSetup" {
		t.Fatalf("no setup: %v", err)
	}
	if err := RegisterSetup("bad", []string{"left", "left"}, basicSetup); err == nil || err.Error() != "native device setup requires a name and at least one distinct port" {
		t.Fatalf("bad ports: %v", err)
	}
	if err := RegisterSetup("test", []string{"left", "right"}, nil); err == nil || err.Error() != "native device must register exactly one setup callback" {
		t.Fatalf("nil setup: %v", err)
	}
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		return s.Attach()
	})
	if err := RegisterSetup("test", []string{"left", "right"}, basicSetup); err == nil || err.Error() != "native device must register exactly one setup callback" {
		t.Fatalf("duplicate registration: %v", err)
	}
	cause := errors.New("writer failed")
	if err := WriteDescriptor(brokenWriter{cause}); !errors.Is(err, cause) || err.Error() != "native device descriptor cannot be written\n  system error: writer failed" {
		t.Fatalf("writer failure: %v", err)
	}
}

func TestChipPowerControlDeclaration(t *testing.T) {
	for _, declared := range []bool{false, true} {
		model, err := configure("chip", metadataPeers{}, func(s *Setup) error {
			if declared {
				if err := s.ControlPower(); err != nil {
					return err
				}
			}
			return s.AttachChip()
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := model.description(); !got.Chip || got.PowerControl != declared {
			t.Fatalf("declaration=%+v", got)
		}
		if err := model.ControlPower(); err == nil || err.Error() != "device setup is sealed" {
			t.Fatalf("sealed mutation: %v", err)
		}
		if err := model.Close(); err != nil {
			t.Fatal(err)
		}
	}
	_, err := configure("host", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.ControlPower(); err != nil {
			return err
		}
		return s.Attach()
	})
	if err == nil || err.Error() != "device power control requires a chip port" {
		t.Fatalf("PCI power ownership: %v", err)
	}
}

func TestChipConsoleControlDeclaration(t *testing.T) {
	for _, declared := range []bool{false, true} {
		model, err := configure("chip", metadataPeers{}, func(s *Setup) error {
			if declared {
				if err := s.ControlConsole(); err != nil {
					return err
				}
				if err := s.ControlConsole(); err == nil || err.Error() != "device setup accepts exactly one console control declaration" {
					t.Fatalf("duplicate declaration: %v", err)
				}
			}
			return s.AttachChip()
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := model.description(); !got.Chip || got.ConsoleControl != declared || got.PowerControl {
			t.Fatalf("declaration=%+v", got)
		}
		if err := model.ControlConsole(); err == nil || err.Error() != "device setup is sealed" {
			t.Fatalf("sealed mutation: %v", err)
		}
		if err := model.Close(); err != nil {
			t.Fatal(err)
		}
	}
	_, err := configure("host", metadataPeers{}, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.ControlConsole(); err != nil {
			return err
		}
		return s.Attach()
	})
	if err == nil || err.Error() != "device console control requires a chip port" {
		t.Fatalf("PCI console ownership: %v", err)
	}
}
