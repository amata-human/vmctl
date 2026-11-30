// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/backend"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	"testing"
)

type resumeDeviceClient struct {
	toolqemu.Client
	request toolqemu.StartRequest
	runtime toolqemu.Runtime
}

func (c *resumeDeviceClient) FinishStart(ctx context.Context, request toolqemu.StartRequest, runtime toolqemu.Runtime) error {
	c.request, c.runtime = request, runtime
	return request.BeforeGuestStart(ctx)
}
func TestResumeBootPreservesDeviceContext(t *testing.T) {
	client := &resumeDeviceClient{}
	machine := domain.Machine{ID: "host", Runtime: &domain.Runtime{Generation: "accepted-generation", QMPPath: "/runtime/qmp.sock"}, Devices: []domain.DeviceAttachment{{DeviceID: "power", Port: "host", Lifecycle: []string{"observe"}, Descriptor: domain.DeviceDescriptor{Filesystem: true}}}}
	gateCalled := false
	err := NewWithClient(client).ResumeBoot(t.Context(), machine, backend.StartOptions{DeviceStateDirectory: "/catalog", DeviceFilesystems: map[string]string{"power": "/catalog/devices/power/files"}}, func(context.Context) error { gateCalled = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !gateCalled || client.runtime.Generation != "accepted-generation" || !client.request.ObserveLifecycle {
		t.Fatalf("lost recovery gate, generation, or observation: %+v", client)
	}
	d := client.request.Devices[0]
	if d.Daemon == nil || d.Daemon.Directory != "/catalog" || d.Daemon.DeviceID != "power" || d.Daemon.Port != "host" {
		t.Fatalf("lost device identity: %+v", d.Daemon)
	}
	if d.FilesystemDirectory != "/catalog/devices/power/files" {
		t.Fatalf("lost filesystem grant: %+v", d)
	}
}
