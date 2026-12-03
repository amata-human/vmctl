// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package native_test

import (
	"encoding/json"
	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"github.com/NVIDIA/vmctl/pkg/device"
	"os"
	"path/filepath"
	"testing"
)

func TestI2CSharedLibraryTransfer(t *testing.T) {
	dir := t.TempDir()
	src, err := filepath.Abs("testdata/i2c")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(dir, "device.so")
	if err := godevice.Build(t.Context(), src, library); err != nil {
		t.Fatal(err)
	}
	config := devicecore.Configuration{Configuration: transport.Configuration{Port: "target"}, Interface: &device.PCIInterface{I2C: &device.I2CTarget{Bus: 2, Address: 0x50}}, Parameters: map[string]string{"value": "A"}}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "launch.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(dir, "driver")
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "compile I2C ABI test", Executable: "cc", Arguments: []string{"-Wall", "-Wextra", "-Werror", "-o", driver, "testdata/i2c-check.c", "-ldl"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "exercise I2C attachment", Executable: driver, Arguments: []string{library, path}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
}
