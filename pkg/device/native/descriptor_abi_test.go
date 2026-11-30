// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestSharedLibraryRejectsMissingAndMismatchedDescriptors(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native devices require Linux")
	}
	directory := t.TempDir()
	source, err := filepath.Abs("testdata/model")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(directory, "device.so")
	if err := godevice.Build(t.Context(), source, library); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver")
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "compile descriptor ABI test", Executable: "cc", Arguments: []string{"-Wall", "-Wextra", "-Werror", "-o", driver, "testdata/descriptor-check.c", "-ldl"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
	newInterface := func() *device.PCIInterface {
		return &device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}, BARs: []uint64{4096, 4096, 4096, 4096, 4096, 4096}}
	}
	writeConfig := func(path string, endpoint *device.PCIInterface) {
		t.Helper()
		data, err := json.Marshal(devicecore.Configuration{Configuration: transport.Configuration{Port: "test"}, Interface: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	valid := filepath.Join(directory, "valid.json")
	writeConfig(valid, newInterface())
	const mismatch = "native device interface does not match its descriptor\n  device: model-test\n  port: test\n  hint: rebuild the device package from this source with 'vm devices build'"
	for _, tc := range []struct {
		name   string
		change func(*device.PCIInterface) *device.PCIInterface
		want   string
	}{
		{"missing", func(*device.PCIInterface) *device.PCIInterface { return nil }, "native device setup requires its expected interface"},
		{"identity", func(p *device.PCIInterface) *device.PCIInterface { p.PCI.DeviceID++; return p }, mismatch},
		{"BAR size", func(p *device.PCIInterface) *device.PCIInterface { p.BARs[0] = 8192; return p }, mismatch},
		{"MSI-X", func(p *device.PCIInterface) *device.PCIInterface {
			p.BARs, p.NoINTx, p.MSIXVectors = p.BARs[:5], true, 2
			return p
		}, mismatch},
		{"readiness", func(p *device.PCIInterface) *device.PCIInterface { p.DeferredReady = true; return p }, mismatch},
		{"vendor capability", func(p *device.PCIInterface) *device.PCIInterface { p.PCIVendorBytes = 4; return p }, mismatch},
		{"VPD", func(p *device.PCIInterface) *device.PCIInterface { p.PCIVPDBytes = 4; return p }, mismatch},
		{"no interrupts", func(p *device.PCIInterface) *device.PCIInterface { p.NoINTx = true; return p }, mismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := filepath.Join(t.TempDir(), "invalid.json")
			writeConfig(invalid, tc.change(newInterface()))
			var stderr bytes.Buffer
			if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "reject invalid native descriptor", Executable: driver, Arguments: []string{library, invalid, valid, tc.want}, Stderr: &stderr, CaptureOutput: true}); err != nil {
				t.Fatalf("%v\n%s", err, stderr.String())
			}
		})
	}
}
