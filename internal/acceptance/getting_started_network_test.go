// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package acceptance

import (
	"path/filepath"
	"testing"

	vmstack "github.com/NVIDIA/vmctl/internal/stack"
)

func TestReusableLibraryStackConfiguration(t *testing.T) {
	stackPath := filepath.Join("testdata", "reusable-library", "stack.yaml")
	config, err := vmstack.Load(stackPath)
	if err != nil {
		t.Fatal(err)
	}
	if config.Version != vmstack.FormatVersionV2 {
		t.Fatalf("stack version = %q, want %q", config.Version, vmstack.FormatVersionV2)
	}
	for name, tag := range map[string]string{"nat": "library/nat-amd64:latest", "dhcp": "library/dhcp-amd64:latest"} {
		machine := config.VMs[name]
		if machine.Image != tag || machine.ImageBuild != nil {
			t.Fatalf("%s image = %#v, want prebuilt %s", name, machine, tag)
		}
	}
	ubuntu := config.VMs["ubuntu"]
	if ubuntu.Image != "library/ubuntu-26.04-amd64:latest" || ubuntu.ImageBuild != nil {
		t.Fatalf("Ubuntu image = %#v", ubuntu)
	}
	if len(config.VMs) != 3 {
		t.Fatalf("machines = %#v, want nat, dhcp, and ubuntu", config.VMs)
	}
}
