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

func TestSharedLibrarySRIOV(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native devices require Linux")
	}
	directory := t.TempDir()
	source, err := filepath.Abs("testdata/sriov")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(directory, "sriov.so")
	if err := godevice.Build(t.Context(), source, library); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver")
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "compile native SR-IOV test", Executable: "cc", Arguments: []string{"-Wall", "-Wextra", "-Werror", "-o", driver, "testdata/sriov-check.c", "-ldl"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(directory, "launch.json")
	if err := os.WriteFile(config, []byte(`{"port":"test","peers":[],"interface":{"pci":{"vendor_id":1,"device_id":2},"bars":[4096],"dma":true,"no_intx":true,"msix_vectors":2,"deferred_ready":true,"pci_vendor_bytes":4,"sriov":{"total_vfs":2,"device_id":3,"dynamic":true}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "exercise native SR-IOV", Executable: driver, Arguments: []string{library, config}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
}
