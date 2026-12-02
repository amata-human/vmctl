// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackStopAllowsSoftwareEmulatedShutdown(t *testing.T) {
	machine, err := stackMachineTransition(t.Context(), "node", "stop stack machine", func(ctx context.Context, target string) (domain.Machine, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("stack stop context has no deadline")
		}
		if remaining := time.Until(deadline); remaining < 55*time.Second {
			t.Fatalf("stack stop deadline remaining = %s, want at least 55s", remaining)
		}
		return domain.Machine{ID: "machine-id", Name: target, State: domain.MachineStopped}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if machine.State != domain.MachineStopped {
		t.Fatalf("stopped stack machine = %#v", machine)
	}
}

func TestStackServicePreparesCanonicalMachineWithoutCLI(t *testing.T) {
	directory := t.TempDir()
	runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: directory})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := runtime.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	store := state.MustNew(directory)
	defer func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	image := domain.Image{
		ID: "image-id", Tag: "demo/base", Hash: "sha256:base", Current: true,
		Arch: "amd64", CPUModel: "qemu64", CPUs: 2, MemoryMiB: 2048,
	}
	if err := store.AddImage(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	value := "worker"
	config := vmstack.Config{
		Version: vmstack.FormatVersionV4, Name: "demo",
		Volumes: map[string]vmstack.VolumeConfig{"data": {Size: "1GiB"}},
		VMs: map[string]vmstack.VMConfig{"node": {
			Image: "demo/base", Accelerator: "tcg", MachineType: "q35", CPUModel: "max", CPUs: 4,
			Volumes: []vmstack.VMVolumeConfig{{Source: "data", ReadOnly: true}},
			Env: map[string]vmstack.EnvValue{
				"ROLE":                               {Value: &value},
				guestenv.SSHAuthorizedKeyEnvironment: {ValueFrom: &vmstack.EnvValueSource{Env: "UNSET_AND_IGNORED"}},
			},
		}},
	}
	plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	resolved, ok := plan.request.Machines["node"]
	if !ok {
		t.Fatalf("plan = %#v", plan)
	}
	stackKey, err := store.Key(t.Context(), plan.request.SSHKeyID)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := stackKey.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Image.ID != image.ID || resolved.Accelerator != acceleration.TCG || resolved.Spec.MachineType != "q35" || resolved.Spec.CPUModel != "max" || resolved.Spec.CPUs != 4 || resolved.Spec.Arch != "x86_64" || resolved.Spec.Environment["ROLE"] != value || resolved.Spec.Environment[guestenv.SSHAuthorizedKeyEnvironment] != strings.TrimSpace(string(publicKey)) {
		t.Fatalf("resolved machine = %#v", resolved)
	}
	if resolved.Spec.Provenance.Environment[guestenv.SSHAuthorizedKeyEnvironment] != machinespec.SourcePlatform {
		t.Fatalf("managed SSH environment provenance = %#v", resolved.Spec.Provenance.Environment)
	}
	if len(resolved.Volumes) != 1 || resolved.Volumes[0].Name != "demo/data" ||
		!resolved.Volumes[0].ReadOnly || !filepath.IsAbs(resolved.Volumes[0].Path) ||
		filepath.Base(resolved.Volumes[0].Path) != "disk.raw" {
		t.Fatalf("resolved volume attachment = %#v", resolved.Volumes)
	}
	machines, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(machines) != 0 {
		t.Fatalf("preparation mutated machines: %#v", machines)
	}
	volumes, err := store.ListVolumes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(volumes) != 0 {
		t.Fatalf("preparation mutated volumes: %#v", volumes)
	}
}

func TestStackRuntimePassesAcceleratorToMachineStart(t *testing.T) {
	var received backend.StartOptions
	runtime := NewStackRuntime(StackRuntimeConfig{
		StartMachine: func(_ context.Context, target string, options ...backend.StartOptions) (domain.Machine, error) {
			if target != "node" || len(options) != 1 {
				t.Fatalf("start target/options = %q/%#v", target, options)
			}
			received = options[0]
			return domain.Machine{ID: "machine-id", State: domain.MachineRunning}, nil
		},
	})
	if _, err := runtime.StartMachine(t.Context(), "node", false, acceleration.TCG); err != nil {
		t.Fatal(err)
	}
	if received.Accelerator != acceleration.TCG || received.WaitForCloudInit {
		t.Fatalf("start options = %#v, want TCG without readiness wait", received)
	}
}

func TestStackBuildReturnsCompletedImagesBeforeFailure(t *testing.T) {
	service := NewStackService(StackServiceConfig{
		BuildImage: func(_ context.Context, request BuildImageRequest) (ImageResponse, error) {
			if !request.NoCache {
				t.Fatal("stack build did not preserve no-cache intent")
			}
			if request.Tag == "demo/second" {
				return ImageResponse{}, errors.New("build failed")
			}
			return ImageResponse{Image: domain.Image{Tag: request.Tag, Hash: "sha256:first"}}, nil
		},
	})
	response, err := service.Build(t.Context(), StackBuildRequest{NoCache: true, Config: vmstack.Config{
		Name: "demo", Images: map[string]vmstack.ImageConfig{
			"demo/first": {Build: "/first"}, "demo/second": {Build: "/second"},
		},
	}})
	if err == nil {
		t.Fatal("Build() error = nil")
	}
	if len(response.Images) != 1 || response.Images[0].Tag != "demo/first" {
		t.Fatalf("Build() response = %#v", response)
	}
}

func TestBlueFieldBoardStackPlan(t *testing.T) {
	dir := t.TempDir()
	app, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	store := state.MustNew(dir)
	defer store.Close()
	img := domain.Image{ID: "flash-id", Tag: "lab/flash", Hash: "sha256:flash", Arch: "aarch64", VirtualSizeBytes: 128 << 20, Current: true}
	if err := store.AddImage(t.Context(), img); err != nil {
		t.Fatal(err)
	}
	cfg := vmstack.Config{Version: vmstack.FormatVersionV6, Name: "trial", VMs: map[string]vmstack.VMConfig{"bmc": {Board: &vmstack.BoardConfig{Type: "bluefield3-bmc"}, Firmware: "/lab/firmware.mtd", Image: img.Tag}}}
	plan, err := app.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	got := plan.request.Machines["bmc"].Spec
	if got.BoardType != domain.BlueFieldBMCBoard || got.MachineType != domain.BlueFieldBMCMachine || got.Arch != "aarch64" || got.MemoryMiB != 1024 || got.CPUs != 2 || got.Firmware != "/lab/firmware.mtd" {
		t.Fatalf("unexpected board spec: %+v", got)
	}
}

func TestBlueFieldFlashSizeDiagnostic(t *testing.T) {
	vm := vmstack.VMConfig{Board: &vmstack.BoardConfig{Type: domain.BlueFieldBMCBoard}}
	_, err := (stackApplication{}).resolveMachineSpec(t.Context(), vmstack.Config{}, "bmc", vm, "machine-id", &domain.Image{VirtualSizeBytes: 1024}, nil, nil)
	want := "writable board flash image has the wrong size\n  machine: bmc\n  board: bluefield3-bmc\n  expected bytes: 134217728\n  actual bytes: 1024"
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) || err.Error() != want {
		t.Fatalf("unexpected flash diagnostic: %v", err)
	}
}
