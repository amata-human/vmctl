// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"io"
	"log"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestThreePortStackBuildAndImageBindings(t *testing.T) {
	// The fixture compiler emits a host ELF; package metadata must agree even
	// when this test's x86 guest image is planned on an ARM development host.
	hostArchitecture := runtime.GOARCH
	b, err := devicetest.Bundle(hostArchitecture)
	if err != nil {
		t.Fatal(err)
	}
	b.Metadata.Device.Ports = devicetest.Ports("host", "dpu", "server")
	b.Config, err = deviceartifact.Encode(b.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	ref, err := name.NewTag(server.Listener.Addr().String()+"/simple:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	client := deviceregistry.Client{}
	if _, err := client.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"build", "image"} {
		t.Run(kind, func(t *testing.T) {
			runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: hostArchitecture})(t.Context(), Scope{StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			runtime.DevicePackages.Registry, runtime.DevicePackages.Platform = client, b.Metadata.Platform
			sources := devicetest.Sources{}
			runtime.DevicePackages.Compiler = sources
			if err := runtime.Devices.Store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "amd64", CPUs: 1, MemoryMiB: 512}); err != nil {
				t.Fatal(err)
			}
			declaration := vmstack.DeviceConfig{Image: ref.Name()}
			if kind == "build" {
				source, _ := sources.Add(t, b.Metadata.Device)
				declaration = vmstack.DeviceConfig{Build: source}
			}
			config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", Devices: map[string]vmstack.DeviceConfig{"link": declaration}, VMs: map[string]vmstack.VMConfig{
				"host": {Image: "base", Arch: "x86_64", Devices: map[string]vmstack.VMDeviceConfig{"client": {Source: "link", Port: "host"}}},
				"dpu":  {Image: "base", Arch: "x86_64", Devices: map[string]vmstack.VMDeviceConfig{"client": {Source: "link", Port: "dpu"}, "server": {Source: "link", Port: "server"}}},
			}}
			if err := config.Validate(); err != nil {
				t.Fatal(err)
			}
			if _, err := runtime.Stacks.Build(t.Context(), StackBuildRequest{Config: config}); err != nil {
				t.Fatal(err)
			}
			plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
			if err != nil {
				t.Fatal(err)
			}
			host, dpu := plan.request.Machines["host"].Devices, plan.request.Machines["dpu"].Devices
			if len(host) != 1 || len(dpu) != 2 || host[0].Port != "host" || dpu[0].Port != "dpu" || dpu[1].Port != "server" {
				t.Fatal("host/DPU membership or binding order changed")
			}
			for _, a := range append(host, dpu...) {
				if len(a.Peers) != 2 || a.DeviceID != host[0].DeviceID || a.Library != host[0].Library {
					t.Fatal("attachments do not share the logical device and its membership")
				}
				for _, peer := range a.Peers {
					if peer.Transport.BindingID != a.Policy.BindingID || peer.Port == a.Port {
						t.Fatal("attachment received another port's launch identity")
					}
				}
			}
		})
	}
}
