// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// Run on a native package build host with the vmctl-enabled arm emulator and
// AAVMF. The guest sets the configuration after fetching USB descriptors.
func TestNativeUSBFirmwareEnumeration(t *testing.T) {
	binary, firmware := os.Getenv("VMCTL_TEST_USB_QEMU"), os.Getenv("VMCTL_TEST_USB_FIRMWARE")
	if binary == "" && firmware == "" {
		t.Skip("set VMCTL_TEST_USB_QEMU and VMCTL_TEST_USB_FIRMWARE to run firmware enumeration")
	}
	if binary == "" || firmware == "" {
		t.Fatal("both the arm QEMU binary and AAVMF firmware path are required")
	}
	work, err := os.MkdirTemp("", "vm-usb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	fixture := "./testdata/usb"
	metadata, err := exec.CommandContext(t.Context(), "go", "run", fixture).Output()
	if err != nil {
		t.Fatalf("read fixture descriptor: %v", err)
	}
	var desc device.Descriptor
	if err = json.Unmarshal(metadata, &desc); err != nil {
		t.Fatal(err)
	}
	if err = device.ValidateDescriptor(desc); err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(work, "model.so")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-buildmode=c-shared", "-o", library, fixture).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %s: %v", out, err)
	}
	request := StartRequest{Name: "usb-test", Architecture: "aarch64", Devices: []NativeDevice{{ID: "peripheral", Library: library, Interface: desc.Ports["usb"], Configuration: transport.Configuration{Port: "usb"}}}}
	request, err = planHardwareForHost(request, "arm64")
	if err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{PIDFile: filepath.Join(work, "qemu.pid")}
	args := []string{"-machine", "virt", "-cpu", "max", "-accel", "tcg", "-nodefaults", "-display", "none", "-m", "512", "-bios", firmware}
	args = append(args, pciBusArguments(request.Hardware)...)
	models, err := nativeDeviceArguments(request, runtime, "aarch64", "virt")
	if err != nil {
		t.Fatal(err)
	}
	args = append(args, models...)
	dir, err := os.Open(work)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	for launch := 1; launch <= 2; launch++ {
		if err = writeDeviceConfigurations(dir, work, request.Devices); err != nil {
			t.Fatal(err)
		}
		func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, args...)
			path := filepath.Join(work, "qemu.log")
			log, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			cmd.Stdout, cmd.Stderr = log, log
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case err := <-done:
					data, _ := os.ReadFile(path)
					t.Fatalf("launch %d exited before USB enumeration: %v\n%s", launch, err, data)
				case <-tick.C:
					data, err := os.ReadFile(path)
					if err != nil {
						cancel()
						<-done
						t.Fatal(err)
					}
					if bytes.Contains(data, []byte("USB fixture configured by guest")) {
						if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
							cancel()
							<-done
							t.Fatal(err)
						}
						if err = <-done; err != nil {
							t.Fatalf("stop launch %d: %v", launch, err)
						}
						return
					}
				}
			}
		}()
	}
}
