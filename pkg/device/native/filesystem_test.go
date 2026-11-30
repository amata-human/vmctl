// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native_test

import (
	"encoding/json"
	"errors"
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

func TestSharedLibraryFilesystemPersistsAndReportsWorkerFailures(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native devices require Linux")
	}
	directory := t.TempDir()
	source, err := filepath.Abs("testdata/filesystem")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(directory, "device.so")
	if err := godevice.Build(t.Context(), source, library); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(directory, "driver")
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "compile filesystem ABI test", Executable: "cc", Arguments: []string{"-Wall", "-Wextra", "-Werror", "-o", driver, "testdata/filesystem-check.c", "-ldl"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
	args := []string{library}
	first, second := filepath.Join(directory, "first"), filepath.Join(directory, "second")
	for _, root := range []string{first, second} {
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for i, root := range []string{first, first, second} {
		port := []string{"host", "dpu", "host"}[i]
		config := devicecore.Configuration{Configuration: transport.Configuration{Port: port}, Filesystem: root,
			Interface: &device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}, BARs: []uint64{4096}, NoINTx: true}}
		data, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, []string{"host.json", "dpu.json", "other.json"}[i])
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	broken := filepath.Join(directory, "broken")
	if err := os.Mkdir(broken, 0700); err != nil {
		t.Fatal(err)
	}
	// A truncated counter fails in the background, after VMDeviceOpen succeeds.
	if err := os.WriteFile(filepath.Join(broken, "counter"), []byte{1}, 0600); err != nil {
		t.Fatal(err)
	}
	config := devicecore.Configuration{Configuration: transport.Configuration{Port: "host"}, Filesystem: broken,
		Interface: &device.PCIInterface{PCI: device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0}, BARs: []uint64{4096}, NoINTx: true}}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "broken.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(directory, "worker.log")
	args = append(args, path, logPath)
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "exercise filesystem ABI", Executable: driver, Arguments: args, CaptureOutput: true}); err != nil {
		var failure *subprocess.Failure
		if errors.As(err, &failure) {
			t.Fatalf("%v\n%s", err, failure.Output)
		}
		t.Fatal(err)
	}
	message, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(message), "native device worker failed\n  device: filesystem-test\n  port: host\n  system error: read saved counter: EOF\n"; got != want {
		t.Fatalf("worker diagnostic = %q, want %q", got, want)
	}
}
