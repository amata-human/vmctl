// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestSharedLibraryPCIVendor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native devices require Linux")
	}
	directory := t.TempDir()
	source, err := filepath.Abs("testdata/pci-vendor")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(directory, "pci-vendor.so")
	if err := godevice.Build(t.Context(), source, library); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver")
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "compile native PCI vendor capability test", Executable: "cc", Arguments: []string{"-Wall", "-Wextra", "-Werror", "-o", driver, "testdata/pci-vendor-check.c", "-ldl"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(directory, "launch.json")
	if err := os.WriteFile(config, []byte(`{"port":"test","peers":[],"interface":{"pci":{"vendor_id":4660,"device_id":4592},"bars":[4096],"pci_vendor_bytes":24}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "exercise native PCI vendor capability", Executable: driver, Arguments: []string{library, config}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
}
