// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package app

import (
	"context"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/firmwareregistry"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact/firmwaretest"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestStackFirmwarePinsGuestVariantAndRequiresRecreation(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/uefi:latest", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	client := firmwareregistry.Client{}
	amd, err := firmwaretest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	arm, err := firmwaretest.Bundle("arm64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Push(t.Context(), ref, []firmwareartifact.Bundle{amd, arm}, false); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	}()
	runtime.FirmwarePackages.Registry = client
	store := state.MustNew(directory)
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "arm64", CPUs: 1, MemoryMiB: 512}); err != nil {
		t.Fatal(err)
	}
	config := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", VMs: map[string]vmstack.VMConfig{"host": {Image: "base", Arch: "arm64", MachineType: "virt,virtualization=on", FirmwareImage: &vmstack.FirmwareImageConfig{Image: ref.Name()}}}}
	application := stackApplication{config: StackServiceConfig{FirmwarePackages: runtime.FirmwarePackages, HostArchitecture: "amd64"}}
	if err := application.prepareFirmwareBuild(t.Context(), StackBuildRequest{Config: config}); err != nil {
		t.Fatal(err)
	}
	incompatible := config.VMs["host"]
	incompatible.MachineType = "unsupported-board,virtualization=on"
	incompatibleConfig := vmstack.Config{Version: vmstack.FormatVersionV5, Name: "lab", VMs: map[string]vmstack.VMConfig{"host": incompatible}}
	if err := application.prepareFirmwareBuild(t.Context(), StackBuildRequest{Config: incompatibleConfig}); err == nil || !strings.Contains(err.Error(), "firmware package is incompatible with this guest") {
		t.Fatalf("incompatible machine type error = %v", err)
	}
	plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	spec := plan.request.Machines["host"].Spec
	if spec.MachineType != "virt,virtualization=on" || spec.Arch != "aarch64" || spec.FirmwareDigest == "" || spec.FirmwareImage != ref.Name() || spec.Firmware == "" {
		t.Fatalf("spec=%+v", spec)
	}
	saved := machineFromResolvedSpec(spec, time.Now())
	saved.State = domain.MachineStopped
	if err := store.Add(t.Context(), saved); err != nil {
		t.Fatal(err)
	}
	arm.Metadata.Version = "2.0.0"
	if _, err := client.Push(t.Context(), ref, []firmwareartifact.Bundle{arm}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.FirmwarePackages.ForArchitecture("arm64").Pull(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	plan, err = runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.request.Machines["host"].Spec.FirmwareDigest; got != saved.FirmwareDigest {
		t.Fatalf("moved tag changed pin: %s", got)
	}
	alias := ref.Context().Tag("2.0.0")
	if _, err := client.Push(t.Context(), alias, []firmwareartifact.Bundle{arm}, false); err != nil {
		t.Fatal(err)
	}
	vm := config.VMs["host"]
	vm.FirmwareImage = &vmstack.FirmwareImageConfig{Image: alias.Name()}
	config.VMs["host"] = vm
	plan, err = runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if field, diff := machinespec.FirstMachineDifference(plan.request.Machines["host"].Spec, saved); !diff || field != machinespec.FieldFirmware {
		t.Fatalf("difference=%s,%v", field, diff)
	}
	loaded, err := store.Resolve(t.Context(), saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.FirmwareDigest != saved.FirmwareDigest || loaded.FirmwareImage != saved.FirmwareImage {
		t.Fatal("firmware pin did not survive persistence")
	}
	if err := runtime.FirmwarePackages.CheckMachine(t.Context(), loaded); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeFirmwareCheckPreventsLaunch(t *testing.T) {
	for _, withVersionReader := range []bool{false, true} {
		name := "without QEMU version reader"
		if withVersionReader {
			name = "with QEMU version reader"
		}
		t.Run(name, func(t *testing.T) {
			var events []string
			dependencies := RuntimeDependencies{Backend: versionWarningBackend{events: &events}}
			if withVersionReader {
				dependencies.QEMUVersion = func(context.Context, string) (string, error) {
					events = append(events, "probe")
					return "9.2.4", nil
				}
			}
			runtime, err := NewRuntimeFactory(dependencies)(t.Context(), Scope{StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			machine := domain.Machine{
				ID: "machine-id", Name: "node", Arch: "x86_64", State: domain.MachineStopped,
				FirmwareImage: "registry.example.com/team/uefi:1.0.0",
			}
			if err := runtime.Devices.Store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			if _, err := runtime.Machines.Start(t.Context(), StartMachineRequest{Target: machine.ID}); err == nil || err.Error() != "saved firmware package digest is missing" {
				t.Fatalf("start error = %v, want missing firmware digest", err)
			}
			saved, err := runtime.Devices.Store.Resolve(t.Context(), machine.ID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.State != domain.MachineStopped || saved.Runtime != nil || len(events) != 0 {
				t.Fatalf("invalid firmware reached launch: machine=%+v, events=%v", saved, events)
			}
		})
	}
}
