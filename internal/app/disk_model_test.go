// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestStackDiskModelReachesMachineRegistration(t *testing.T) {
	dir := t.TempDir()
	runtime, err := NewRuntimeFactory(RuntimeDependencies{HostArchitecture: "amd64"})(t.Context(), Scope{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	store := state.MustNew(dir)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.AddImage(t.Context(), domain.Image{ID: "base-id", Tag: "base", Hash: "sha256:base", Current: true, Arch: "amd64", CPUs: 2, MemoryMiB: 2048}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(path, []byte(`version: "0.6"
name: storage
volumes:
  data:
    size: 1GiB
vms:
  dpu:
    image: base
    volumes:
      default:
        controller: nvme
      storage:
        source: data
        controller: nvme
`), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := vmstack.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := runtime.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	machine := machineFromResolvedSpec(plan.request.Machines["dpu"].Spec, time.Now())
	attachments := plan.request.Machines["dpu"].Volumes
	if len(attachments) != 1 || attachments[0].Controller != "nvme" {
		t.Fatalf("named volume controller lost: %+v", attachments)
	}
	if machine.PrimaryDisk.Controller != "nvme" {
		t.Fatalf("stack disk model lost before registration: %#v", machine)
	}
}
