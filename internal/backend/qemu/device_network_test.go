// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"github.com/NVIDIA/vmctl/internal/backend"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
	"os"
	"testing"
)

func TestDeviceNetworkUsesNativeGrantWithoutGuestNIC(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "tap-fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	m := domain.Machine{NICs: []domain.MachineNIC{{NetworkID: "fabric", NativeDevice: "nic"}}, Devices: []domain.DeviceAttachment{{Name: "nic", Port: "dpu", Descriptor: domain.DeviceDescriptor{Ports: map[string]device.PCIInterface{"dpu": {Network: true}}}}}}
	attachment := domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: "fabric", NativeDevice: "nic", TapFile: file}}}
	request := startRequest(m, attachment, backend.StartOptions{})
	if len(request.NICs) != 0 || len(request.Devices) != 1 || request.Devices[0].NetworkFile != file {
		t.Fatalf("request NICs=%+v, devices=%+v", request.NICs, request.Devices)
	}
	runtime := runtimeResult(toolqemu.Runtime{PIDFile: "/pid"}, attachment)
	if len(runtime.NICs) != 1 || runtime.NICs[0].DeviceID != "" || runtime.NICs[0].NetdevID != "" {
		t.Fatalf("runtime=%+v", runtime)
	}
}
