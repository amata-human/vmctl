// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestNativeBindingAcceptsDefaultGuestMachineType(t *testing.T) {
	for _, tc := range []struct{ arch, machine string }{{"amd64", ""}, {"arm64", ""}, {"amd64", "pc-q35-11.1"}, {"arm64", "virt-11.1"}} {
		arch := tc.arch
		t.Run(arch+"/"+tc.machine, func(t *testing.T) {
			directory := t.TempDir()
			runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: arch})(t.Context(), Scope{StateDir: directory})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			sources := devicetest.Sources{}
			runtime.DevicePackages.Compiler = sources
			store := state.MustNew(directory)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: arch, CPUs: 1, MemoryMiB: 512}); err != nil {
				t.Fatal(err)
			}
			source, _ := sources.Add(t, devicetest.Simple())
			config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab",
				Devices: map[string]vmstack.DeviceConfig{"simple0": {Build: source}, "simple1": {Build: source}},
				VMs: map[string]vmstack.VMConfig{"host0": {Image: "base", MachineType: tc.machine, Devices: map[string]vmstack.VMDeviceConfig{
					"second": {Source: "simple0", Port: "left"}, "first": {Source: "simple1", Port: "right"},
				}}}}
			plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
			if err != nil {
				t.Fatal(err)
			}
			resolved := plan.request.Machines["host0"]
			if resolved.Spec.MachineType != tc.machine {
				t.Fatalf("machine type changed: got %q, want %q", resolved.Spec.MachineType, tc.machine)
			}
			if len(resolved.Devices) != 2 || resolved.Devices[0].Name != "first" || resolved.Devices[0].Port != "right" || resolved.Devices[0].Source != "lab/simple1" || resolved.Devices[1].Name != "second" || resolved.Devices[1].Source != "lab/simple0" {
				t.Fatal("native bindings were not resolved in binding-name order")
			}
			first, second := resolved.Devices[0], resolved.Devices[1]
			// Identical source shares one immutable cached package, like an image.
			if first.Library != second.Library || first.DeviceID == second.DeviceID || first.Policy.BindingID == "" || second.Policy.BindingID == "" || first.Policy.BindingID == second.Policy.BindingID || first.Policy.Address == second.Policy.Address {
				t.Fatal("independent devices share an identity or transport address")
			}
		})
	}
}

func TestStackDeviceImagesPrepareBindingsAndRejectUnknownPorts(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/simple:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	b, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	client := deviceregistry.Client{}
	if _, err := client.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"left", "absent"} {
		t.Run(port, func(t *testing.T) {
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
			runtime.DevicePackages.Registry = client
			runtime.DevicePackages.Platform = b.Metadata.Platform
			// Image declarations never compile source.
			runtime.DevicePackages.Compiler = devicetest.Sources{}
			if err := runtime.Devices.Store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "amd64", CPUs: 1, MemoryMiB: 512}); err != nil {
				t.Fatal(err)
			}
			config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", Devices: map[string]vmstack.DeviceConfig{"simple0": {Image: ref.Name()}}, VMs: map[string]vmstack.VMConfig{"host0": {Image: "base", Devices: map[string]vmstack.VMDeviceConfig{"simple": {Source: "simple0", Port: port, PCIAddress: "0000:03:00.0"}}}}}
			if err := config.Validate(); err != nil {
				t.Fatal(err)
			}
			_, buildErr := runtime.Stacks.Build(t.Context(), StackBuildRequest{Config: config})
			plan, upErr := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
			if port == "absent" {
				want := "device binding references an unknown port\n  VM: host0\n  device: simple0\n  port: absent\n  hint: use a port declared by the device"
				for _, err := range []error{buildErr, upErr} {
					if err == nil || err.Error() != want {
						t.Fatalf("unknown image port: %v; want %s", err, want)
					}
				}
				return
			}
			if buildErr != nil || upErr != nil {
				t.Fatalf("build=%v, up=%v", buildErr, upErr)
			}
			bindings := plan.request.Machines["host0"].Devices
			if len(bindings) != 1 || bindings[0].Port != "left" || bindings[0].PCIAddress != "0000:03:00.0" || bindings[0].Source != "lab/simple0" || bindings[0].Policy.BindingID == "" || !strings.Contains(bindings[0].Library, "/device-packages/") {
				t.Fatal("image binding was not prepared")
			}
		})
	}
}

func TestStackDeviceTagUpdateStagesWithoutApplyingDuringBuild(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/simple:1", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	client := deviceregistry.Client{}
	if _, err := client.Push(t.Context(), ref, []deviceartifact.Bundle{bundle}, false); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	runtime.DevicePackages.Registry = client
	runtime.DevicePackages.Platform = bundle.Metadata.Platform
	if err := runtime.Devices.Store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "amd64", CPUs: 1, MemoryMiB: 512}); err != nil {
		t.Fatal(err)
	}
	config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", Devices: map[string]vmstack.DeviceConfig{"simple": {Image: ref.Name()}}, VMs: map[string]vmstack.VMConfig{"host": {Image: "base", Devices: map[string]vmstack.VMDeviceConfig{"dev": {Source: "simple", Port: "left"}}}}}
	if _, err := runtime.Stacks.Build(t.Context(), StackBuildRequest{Config: config}); err != nil {
		t.Fatal(err)
	}
	original, err := runtime.Devices.Resolve(t.Context(), "lab/simple")
	if err != nil {
		t.Fatal(err)
	}
	bundle.Metadata.Version = "2.0.0"
	bundle.Config, err = deviceartifact.Encode(bundle.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	next := ref.Context().Tag("2")
	if _, err := client.Push(t.Context(), next, []deviceartifact.Bundle{bundle}, false); err != nil {
		t.Fatal(err)
	}
	config.Devices["simple"] = vmstack.DeviceConfig{Image: next.Name()}
	if _, err := runtime.Stacks.Build(t.Context(), StackBuildRequest{Config: config}); err != nil {
		t.Fatal(err)
	}
	plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.request.DeviceUpdates) != 1 {
		t.Fatal("tag change did not produce an update")
	}
	update := plan.request.DeviceUpdates[0]
	if update.Expected.ImageDigest != original.ImageDigest || update.Desired.ImageDigest == original.ImageDigest || plan.request.Machines["host"].Devices[0].Library != update.Desired.Library {
		t.Fatal("update did not resolve the replacement package")
	}
	saved, err := runtime.Devices.Resolve(t.Context(), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ImageDigest != original.ImageDigest || saved.Image != original.Image {
		t.Fatal("build or prepare changed the live device")
	}
}

// A rebuilt source directory must behave like a changed image tag: staged by
// build, planned as a verified update, and a no-op when the output is unchanged.
func TestStackDeviceSourceChangeStagesUpdateLikeTag(t *testing.T) {
	runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	sources := devicetest.Sources{}
	runtime.DevicePackages.Compiler = sources
	if err := runtime.Devices.Store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "amd64", CPUs: 1, MemoryMiB: 512}); err != nil {
		t.Fatal(err)
	}
	source, compiler := sources.Add(t, devicetest.Simple())
	config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", Devices: map[string]vmstack.DeviceConfig{"simple": {Build: source}}, VMs: map[string]vmstack.VMConfig{"host": {Image: "base", Devices: map[string]vmstack.VMDeviceConfig{"dev": {Source: "simple", Port: "left"}}}}}
	if _, err := runtime.Stacks.Build(t.Context(), StackBuildRequest{Config: config}); err != nil {
		t.Fatal(err)
	}
	original, err := runtime.Devices.Resolve(t.Context(), "lab/simple")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil || len(plan.request.DeviceUpdates) != 0 {
		t.Fatalf("unchanged source planned updates=%+v err=%v", plan.request.DeviceUpdates, err)
	}
	compiler.Revision = 1
	if _, err := runtime.Stacks.Build(t.Context(), StackBuildRequest{Config: config}); err != nil {
		t.Fatal(err)
	}
	plan, err = runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.request.DeviceUpdates) != 1 {
		t.Fatal("source change did not produce an update")
	}
	update := plan.request.DeviceUpdates[0]
	if update.Expected.ImageDigest != original.ImageDigest || update.Desired.ImageDigest == original.ImageDigest || update.Desired.Build != source || plan.request.Machines["host"].Devices[0].Library != update.Desired.Library {
		t.Fatal("update did not resolve the rebuilt package")
	}
	saved, err := runtime.Devices.Resolve(t.Context(), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ImageDigest != original.ImageDigest || saved.Library != original.Library {
		t.Fatal("build or prepare changed the live device")
	}
}

func TestPackagedChipBindingsDoNotUsePCICapacity(t *testing.T) {
	b, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	b.Metadata.Device.Ports["right"] = device.PCIInterface{Chip: true}
	b.Config, err = deviceartifact.Encode(b.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	registryServer := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer registryServer.Close()
	ref, err := name.NewTag(registryServer.Listener.Addr().String()+"/power:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	client := deviceregistry.Client{}
	if _, err := client.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct{ port, arch, address, board string }{
		{port: "left", arch: "amd64"},
		{port: "right", arch: "amd64"},
		{port: "right", arch: "arm64"},
		{port: "right", arch: "amd64", address: "0000:03:00.0"},
		{port: "left", arch: "arm64", board: domain.BlueFieldBMCBoard},
		{port: "right", arch: "arm64", board: domain.BlueFieldBMCBoard},
	} {
		port := scenario.port
		t.Run(port+"/"+scenario.arch+"/"+scenario.address+"/"+scenario.board, func(t *testing.T) {
			runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			runtime.DevicePackages.Registry, runtime.DevicePackages.Platform = client, b.Metadata.Platform
			if err := runtime.Devices.Store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: scenario.arch, VirtualSizeBytes: 128 << 20, CPUs: 1, MemoryMiB: 512}); err != nil {
				t.Fatal(err)
			}
			config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", Devices: map[string]vmstack.DeviceConfig{}, VMs: map[string]vmstack.VMConfig{}}
			vm := vmstack.VMConfig{Image: "base", Arch: scenario.arch, Devices: map[string]vmstack.VMDeviceConfig{}}
			if scenario.board != "" {
				vm.Board = &vmstack.BoardConfig{Type: scenario.board}
				vm.Firmware = "/lab/boot.mtd"
			}
			for i := range 14 {
				id := fmt.Sprintf("device%d", i)
				config.Devices[id] = vmstack.DeviceConfig{Image: ref.Name()}
				vm.Devices[id] = vmstack.VMDeviceConfig{Source: id, Port: port}
			}
			if scenario.address != "" {
				attachment := vm.Devices["device0"]
				attachment.PCIAddress = scenario.address
				vm.Devices["device0"] = attachment
			}
			config.VMs["node"] = vm
			if err := config.Validate(); err != nil {
				t.Fatalf("capacity checked before resolving interfaces: %v", err)
			}
			plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
			if scenario.board != "" && port == "left" {
				want := "device port requires a native PCI function, which this guest platform does not support\n  VM: node\n  board: bluefield3-bmc\n  architecture: aarch64\n  binding: device0\n  device: device0\n  port: left"
				if err == nil || err.Error() != want {
					t.Fatalf("error=%v; want %s", err, want)
				}
			} else if port != "left" && scenario.address != "" {
				want := "power-only device port cannot have a PCI address\n  VM: node\n  attachment: device0\n  hint: omit pci_address from the power-only attachment"
				if err == nil || err.Error() != want {
					t.Fatalf("error=%v; want %s", err, want)
				}
			} else if err != nil || len(plan.request.Machines["node"].Devices) != 14 {
				t.Fatalf("chip bindings: %v", err)
			}
		})
	}
}
