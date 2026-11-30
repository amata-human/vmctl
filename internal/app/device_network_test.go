// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"testing"
)

func TestStackNativeUplinkPlan(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "unsupported", true: "supported"}[enabled], func(t *testing.T) {
			directory := t.TempDir()
			runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			store := state.MustNew(directory)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "amd64", CPUs: 1, MemoryMiB: 512}); err != nil {
				t.Fatal(err)
			}
			sources := devicetest.Sources{}
			runtime.DevicePackages.Compiler = sources
			descriptor := devicetest.Simple()
			port := descriptor.Ports["left"]
			port.Network = enabled
			descriptor.Ports["left"] = port
			source, _ := sources.Add(t, descriptor)
			config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", Networks: map[string]vmstack.NetworkConfig{"fabric": {}}, Devices: map[string]vmstack.DeviceConfig{"nic": {Build: source}}, VMs: map[string]vmstack.VMConfig{"dpu": {Image: "base", Devices: map[string]vmstack.VMDeviceConfig{"nic": {Source: "nic", Port: "left", Network: "fabric"}}}}}
			plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
			if !enabled {
				want := "device port does not support a network uplink\n  VM: dpu\n  attachment: nic\n  port: left"
				if err == nil || err.Error() != want {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			resolved := plan.request.Machines["dpu"]
			if len(resolved.Spec.NICs) != 1 || resolved.Spec.NICs[0].NativeDevice != "nic" || resolved.Spec.NICs[0].Slot != 0 || resolved.Spec.NICs[0].MAC != "" {
				t.Fatalf("NICs=%+v", resolved.Spec.NICs)
			}
		})
	}
}
