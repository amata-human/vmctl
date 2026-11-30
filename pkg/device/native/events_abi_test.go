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

func TestSharedLibraryEventsAndVirtualFunctions(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native devices require Linux")
	}
	directory := t.TempDir()
	source, err := filepath.Abs("testdata/events")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(directory, "events.so")
	if err := godevice.Build(t.Context(), source, library); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver")
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "compile native event test", Executable: "cc", Arguments: []string{"-Wall", "-Wextra", "-Werror", "-pthread", "-o", driver, "testdata/events-check.c", "-ldl"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(directory, "launch.json")
	if err := os.WriteFile(config, []byte(`{"port":"test","peers":[],"interface":{"pci":{"vendor_id":1,"device_id":2},"bars":[4096],"dma":true,"events":true,"no_intx":true,"msix_vectors":1,"sriov":{"total_vfs":1,"device_id":3}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "exercise native events", Executable: driver, Arguments: []string{library, config}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
}
