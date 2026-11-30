// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"context"
	vmbackend "github.com/NVIDIA/vmctl/internal/backend"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/nativeqemu"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installedFixture(t *testing.T, id, version string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, isa := range []string{"x86_64", "aarch64"} {
		if err := os.WriteFile(filepath.Join(dir, "bin", "qemu-system-"+isa), []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := nativeqemu.WriteManifest(t.Context(), dir, id, version); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSelectedLaunchSurvivesDefaultRuntimeUpgrade(t *testing.T) {
	a := strings.Repeat("a", 64)
	b := strings.Repeat("b", 64)
	first := installedFixture(t, a, "10.2.4")
	second := installedFixture(t, b, "11.1.0")
	backend := New("", vmdconfig.VMDConfig{QEMURuntimePath: first, QEMURuntimeBuildID: a})
	selected, err := backend.selectRuntime(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	backend.Config.QEMURuntimePath = second
	backend.Config.QEMURuntimeBuildID = b
	prepared, err := backend.selectRuntime(t.Context(), selected)
	if err != nil || prepared.BuildID != a || prepared.Directory != first {
		t.Fatalf("prepared launch switched: %#v %v", prepared, err)
	}
	next, err := backend.selectRuntime(t.Context(), nil)
	if err != nil || next.BuildID != b {
		t.Fatalf("next launch not upgraded: %#v %v", next, err)
	}
}

func TestPinMachinePreservesVersionedHardwareOnUpgrade(t *testing.T) {
	id := strings.Repeat("a", 64)
	dir := installedFixture(t, id, "11.1.0")
	client := toolqemu.NewLive("")
	client.HostArchitecture = "amd64"
	client.VersionOutput = func(_ context.Context, spec subprocess.Spec) ([]byte, error) {
		if spec.Operation != "inspect QEMU machine types" {
			t.Fatalf("invalid operation %q", spec.Operation)
		}
		if spec.Executable != filepath.Join(dir, "bin", "qemu-system-x86_64") {
			t.Fatalf("unexpected executable %q", spec.Executable)
		}
		return []byte("q35 Standard PC (alias of pc-q35-11.1)\npc-q35-11.1 Standard PC\npc-q35-10.2 Standard PC\n"), nil
	}
	backend := NewWithClient(client, vmdconfig.VMDConfig{QEMURuntimePath: dir, QEMURuntimeBuildID: id})
	for requested, want := range map[string]string{"q35": "pc-q35-11.1", "pc-q35-10.2": "pc-q35-10.2"} {
		machine, err := backend.PinMachine(t.Context(), domain.Machine{Arch: "amd64", MachineType: requested})
		if err != nil || machine.MachineType != want {
			t.Fatalf("pin %q: %#v %v", requested, machine, err)
		}
	}
}

func TestRestoreUsesConfiguredPreinstalledDirectory(t *testing.T) {
	id := strings.Repeat("d", 64)
	dir := installedFixture(t, id, "11.1.0")
	b := New("", vmdconfig.VMDConfig{QEMURuntimePath: dir, QEMURuntimeBuildID: id})
	m, err := b.SelectRestoreRuntime(t.Context(), domain.Machine{}, "11.1.0", id, false)
	if err != nil || m.QEMU == nil || m.QEMU.Directory != dir || m.QEMU.BuildID != id {
		t.Fatalf("restore ignored configured runtime: %#v %v", m, err)
	}
}

func TestPreparedRuntimeRejectsChangedVersionMetadata(t *testing.T) {
	id := strings.Repeat("a", 64)
	dir := installedFixture(t, id, "11.1.0")
	b := New("", vmdconfig.VMDConfig{QEMURuntimePath: dir, QEMURuntimeBuildID: id})
	saved, err := b.selectRuntime(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := nativeqemu.WriteManifest(t.Context(), dir, id, "10.2.4"); err != nil {
		t.Fatal(err)
	}
	_, err = b.selectRuntime(t.Context(), saved)
	want := "prepared QEMU runtime version changed\n  build ID: " + id + "\n  expected version: 11.1.0\n  actual version: 10.2.4"
	if err == nil || err.Error() != want {
		t.Fatalf("version change: %v", err)
	}
}

func TestPreflightPlatformSurvivesUpgradeBeforeCreation(t *testing.T) {
	id := strings.Repeat("a", 64)
	dir := installedFixture(t, id, "11.1.0")
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	client := toolqemu.NewLive(runtimeDir)
	queries := 0
	client.VersionOutput = func(_ context.Context, spec subprocess.Spec) ([]byte, error) {
		queries++
		return []byte("virt ARM (alias of virt-11.1)\nvirt-11.1 ARM\n"), nil
	}
	b := NewWithClient(client, vmdconfig.VMDConfig{QEMURuntimePath: dir, QEMURuntimeBuildID: id})
	requested, err := domain.ParseRequestedPlatform("arm64", "virt,gic-version=3")
	if err != nil {
		t.Fatal(err)
	}
	platform, err := b.ResolvePlatform(t.Context(), requested, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.Config.QEMURuntimePath = installedFixture(t, strings.Repeat("b", 64), "11.2.0")
	b.Config.QEMURuntimeBuildID = strings.Repeat("b", 64)
	machine, err := b.PinMachine(t.Context(), domain.Machine{Arch: "aarch64", MachineType: platform.Machine, QEMU: &platform.Runtime})
	if err != nil {
		t.Fatal(err)
	}
	if queries != 1 || machine.MachineType != "virt-11.1,gic-version=3" || machine.QEMU.BuildID != id || machine.QEMU.Directory != dir {
		t.Fatalf("preflight identity changed: machine=%+v runtime=%+v queries=%d", machine, machine.QEMU, queries)
	}

	machine.ID, machine.Name, machine.CPUs, machine.MemoryMiB = "node", "node", 1, 512
	prepared, err := b.PrepareStart(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.QEMU == nil || prepared.QEMU.BuildID != id || prepared.QEMU.Directory != dir || prepared.QEMU.MachineType != platform.Machine {
		t.Fatalf("launch discarded preflight identity: %+v", prepared.QEMU)
	}
}

func TestRestoreRejectsSameFamilySubstitution(t *testing.T) {
	id := strings.Repeat("d", 64)
	dir := installedFixture(t, id, "11.1.0")
	b := New("", vmdconfig.VMDConfig{QEMURuntimePath: dir, QEMURuntimeBuildID: id})
	captured := &domain.QEMURuntime{MachineType: "virt-11.0", BuildID: id, Version: "11.1.0", Directory: "/source"}
	machine := domain.Machine{Arch: "aarch64", MachineType: "virt-11.1", Runtime: &domain.Runtime{QEMU: captured}}
	_, err := b.SelectRestoreRuntime(t.Context(), machine, "11.1.0", id, false)
	want := "restore requires the captured guest platform\n  captured machine: virt-11.0\n  requested machine: virt-11.1\n  captured QEMU version: 11.1.0\n  selected QEMU version: 11.1.0\n  captured build ID: " + id + "\n  selected build ID: " + id
	if err == nil || err.Error() != want {
		t.Fatalf("restore diagnostic = %v", err)
	}
}

func TestStartRequestRuntimeIdentityPrecedence(t *testing.T) {
	saved := &domain.QEMURuntime{BuildID: "registration", Version: "11.1.0", Directory: "/registration"}
	prepared := &domain.QEMURuntime{BuildID: "prepared", Version: "11.0.0", Directory: "/prepared"}
	for _, tc := range []struct {
		name    string
		runtime *domain.Runtime
		restore string
		want    *domain.QEMURuntime
	}{
		{name: "new launch", want: saved},
		{name: "restore", restore: "execution-state", want: saved},
		{name: "prepared launch", runtime: &domain.Runtime{QEMU: prepared}, want: prepared},
		{name: "legacy runtime without identity", runtime: &domain.Runtime{}, want: saved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := startRequest(domain.Machine{QEMU: saved, Runtime: tc.runtime}, domain.NetworkAttachment{}, vmbackend.StartOptions{RestoreExecution: tc.restore})
			if request.QEMU != tc.want {
				t.Fatalf("selected runtime = %+v, want %+v", request.QEMU, tc.want)
			}
		})
	}
}
