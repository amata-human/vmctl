// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"encoding/json"
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/pkg/device"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeNetworkGrantValidation(t *testing.T) {
	for _, tc := range []struct {
		enabled bool
		fd      int
		want    string
	}{{true, 4, ""}, {false, 4, "device network grant is invalid"}, {true, 2, "device network grant is invalid"}, {false, 0, ""}} {
		dir := t.TempDir()
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		d := NativeDevice{NetworkFD: tc.fd, Interface: device.PCIInterface{Network: tc.enabled}, Configuration: transport.Configuration{Port: "dpu"}}
		err = writeDeviceConfigurations(f, dir, []NativeDevice{d})
		if closeErr := f.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if tc.want != "" {
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error=%v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, nativeConfigName(0)))
		if err != nil {
			t.Fatal(err)
		}
		var c devicecore.Configuration
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		if c.NetworkFD != tc.fd {
			t.Fatal("network grant lost")
		}
	}
}
func TestNativeNetworkMissingDescriptor(t *testing.T) {
	request := StartRequest{Devices: []NativeDevice{{NetworkRequired: true}}}
	_, err := nativeDeviceArguments(request, Runtime{}, "x86_64", "q35")
	if err == nil || err.Error() != "device network descriptor is missing" {
		t.Fatalf("error=%v", err)
	}
}
