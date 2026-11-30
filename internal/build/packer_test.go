// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package build

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"

	toolpacker "github.com/NVIDIA/vmctl/internal/clients/packer"
	packerdry "github.com/NVIDIA/vmctl/internal/clients/packer/dryrun"
	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	qemuimgdry "github.com/NVIDIA/vmctl/internal/clients/qemuimg/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestPackerBuildCreatesCanonicalChildLayer(t *testing.T) {
	parentPath := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(parentPath, []byte("parent qcow payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(childPath, []byte("child qcow payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent := domain.Image{
		Hash: "sha256:" + strings.Repeat("a", 64), DiskPath: parentPath,
		Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 8 << 30, Managed: true,
	}
	artifact := toolpacker.Artifact{DiskPath: childPath}
	recipe := domain.ImageRecipe{Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048}
	packer := packerdry.New(artifact)
	disks := qemuimgdry.New()
	disks.SetInfo(parentPath, qemuimg.Info{Format: "qcow2", VirtualSizeBytes: parent.VirtualSizeBytes})
	disks.SetInfo(childPath, qemuimg.Info{
		Format: "qcow2", VirtualSizeBytes: 12 << 30,
		BackingFilename: parentPath, FullBackingFilename: parentPath,
	})
	image, err := NewPackerWithClients(packer, disks).Build(t.Context(), buildDirectory(t), map[string]string{"release": "stable"}, &parent, recipe)
	if err != nil {
		t.Fatal(err)
	}
	if image.ParentHash != parent.Hash || image.VirtualSizeBytes != 12<<30 {
		t.Fatalf("child image = %#v", image)
	}
	digest, err := fileDigest(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	variables := packer.Actions()[0].Request.Variables
	if variables["vm_parent_url"] != "file://"+parentPath || variables["vm_parent_checksum"] != digest || variables["vm_parent_virtual_size_bytes"] != strconv.FormatInt(parent.VirtualSizeBytes, 10) {
		t.Fatalf("Packer parent variables = %#v", variables)
	}
	actions := disks.Actions()
	if len(actions) != 3 || actions[0].Operation != qemuimg.OperationInspect || actions[1].Operation != qemuimg.OperationInspect || actions[2].Rebase == nil {
		t.Fatalf("qemu-img actions = %#v", actions)
	}
	wantBacking := filepath.Join("..", strings.TrimPrefix(parent.Hash, "sha256:"), filepath.Base(parentPath))
	if actions[2].Rebase.BackingPath != wantBacking || !actions[2].Rebase.Unsafe {
		t.Fatalf("canonical rebase = %#v", actions[2].Rebase)
	}
}

func TestPackerInspectsRecipeThroughTypedClient(t *testing.T) {
	directory := buildDirectory(t)
	absDirectory, err := filepath.Abs(directory)
	if err != nil {
		t.Fatal(err)
	}
	client := packerdry.New(toolpacker.Artifact{})
	client.SetRecipe(absDirectory, toolpacker.Recipe{Parent: "library/base", Format: "raw", Architecture: "aarch64", CPUs: 4, MemoryMiB: 4096})
	recipe, err := NewPackerWithClient(client).Inspect(t.Context(), directory, map[string]string{"release": "stable"})
	if err != nil || recipe.Parent != "library/base" || recipe.Format != "raw" || recipe.Arch != "aarch64" || recipe.CPUs != 4 || recipe.MemoryMiB != 4096 {
		t.Fatalf("Inspect = %#v, %v", recipe, err)
	}
}

func TestPackerBuildRejectsChildDiskShrink(t *testing.T) {
	parentPath := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(parentPath, []byte("parent"), 0o600); err != nil {
		t.Fatal(err)
	}
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	parent := domain.Image{Hash: "sha256:" + strings.Repeat("b", 64), DiskPath: parentPath, Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 8 << 30}
	disks := qemuimgdry.New()
	disks.SetInfo(parentPath, qemuimg.Info{Format: "qcow2", VirtualSizeBytes: parent.VirtualSizeBytes})
	disks.SetInfo(childPath, qemuimg.Info{Format: "qcow2", VirtualSizeBytes: 4 << 30, FullBackingFilename: parentPath})
	_, err := NewPackerWithClients(packerdry.New(toolpacker.Artifact{DiskPath: childPath}), disks).
		Build(t.Context(), buildDirectory(t), nil, &parent, domain.ImageRecipe{Format: "qcow2", Arch: "x86_64"})
	want := "child image cannot shrink its parent disk\n" +
		"  parent image: " + parent.Hash + "\n" +
		"  parent virtual size: 8589934592\n" +
		"  child virtual size: 4294967296\n" +
		"  hint: increase disk_size in Image.pkr.hcl to at least the parent virtual size"
	if err == nil || err.Error() != want {
		t.Fatalf("Build error = %q, want %q", err, want)
	}
}

func buildDirectory(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, Entrypoint), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestPackerBuildMapsArtifactAndSemanticRequest(t *testing.T) {
	directory := buildDirectory(t)
	artifact := toolpacker.Artifact{DiskPath: "/output/disk.qcow2"}
	recipe := domain.ImageRecipe{
		Format: "qcow2", Arch: "aarch64", CPUModel: "max", CPUs: 4, MemoryMiB: 4096,
		BootOnceNetwork: true, SSHUser: "ubuntu",
	}
	client := packerdry.New(artifact)
	variables := map[string]string{"release": "stable"}
	disks := qemuimgdry.New()
	disks.SetInfo(artifact.DiskPath, qemuimg.Info{Format: "qcow2", VirtualSizeBytes: 8 << 30})
	image, err := NewPackerWithClients(client, disks).Build(t.Context(), directory, variables, nil, recipe)
	if err != nil {
		t.Fatal(err)
	}
	if image.DiskPath != artifact.DiskPath || image.Arch != recipe.Arch || image.CPUModel != "max" || image.CPUs != 4 || image.MemoryMiB != 4096 || !image.BootOnceNetwork || image.SSHUser != "ubuntu" {
		t.Fatalf("image = %#v", image)
	}
	absDirectory, err := filepath.Abs(directory)
	if err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	want := toolpacker.BuildRequest{Directory: absDirectory, Variables: variables}
	if len(actions) != 1 || !reflect.DeepEqual(actions[0].Request, want) {
		t.Fatalf("actions = %#v, want request %#v", actions, want)
	}
}

func TestPackerBuildRequiresConventionalEntrypoint(t *testing.T) {
	client := packerdry.New(toolpacker.Artifact{})
	_, err := NewPackerWithClient(client).Build(t.Context(), t.TempDir(), nil, nil, domain.ImageRecipe{})
	if err == nil || !strings.Contains(err.Error(), Entrypoint) {
		t.Fatalf("error = %v", err)
	}
	if len(client.Actions()) != 0 {
		t.Fatalf("Packer called despite invalid entrypoint: %#v", client.Actions())
	}
}

func TestPackerMapsMissingToolDiagnostic(t *testing.T) {
	client := packerdry.New(toolpacker.Artifact{})
	client.AddFault(packerdry.Fault{Err: toolpacker.ErrNotInstalled})
	_, err := NewPackerWithClient(client).Build(t.Context(), buildDirectory(t), nil, nil, domain.ImageRecipe{})
	const want = "image builder is not installed\n  required executable: packer\n  hint: install Packer and retry"
	if err == nil || err.Error() != want || !errors.Is(err, toolpacker.ErrNotInstalled) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestPackerCommandDiagnosticIncludesPhaseAndCommand(t *testing.T) {
	for _, test := range []struct {
		stage   toolpacker.Stage
		args    []string
		summary string
	}{
		{toolpacker.StageInspect, []string{"inspect", "-machine-readable", Entrypoint}, "image recipe inspection failed"},
		{toolpacker.StageInitialize, []string{"init", Entrypoint}, "image builder initialization failed"},
		{toolpacker.StageBuild, []string{"build", "-machine-readable", "-force", Entrypoint}, "image build failed"},
	} {
		t.Run(string(test.stage), func(t *testing.T) {
			cause := errors.New("exit status 1")
			err := packerFailure("/build", &toolpacker.CommandError{
				Stage: test.stage, Executable: "packer", Arguments: test.args, Cause: cause,
			})
			want := test.summary + "\n" +
				"  build directory: /build\n" +
				"  builder: packer\n" +
				"  phase: " + string(test.stage) + "\n" +
				"  failing command: packer " + strings.Join(test.args, " ") + "\n" +
				"  system error: " + string(test.stage) + " with packer: exit status 1"
			if err.Error() != want || !errors.Is(err, cause) {
				t.Fatalf("error = %q, want %q with originating cause", err, want)
			}
		})
	}
}

func TestPackerMapsInvalidRecipeMetadataDiagnostic(t *testing.T) {
	cause := errors.New("invalid local value")
	err := packerFailure("/build", &toolpacker.RecipeError{
		Problem: toolpacker.RecipeInvalidMetadata, Field: "local.vm_cpus", Cause: cause,
	})
	want := "image recipe metadata is invalid\n" +
		"  build directory: /build\n" +
		"  problem: invalid-metadata\n" +
		"  field: local.vm_cpus\n" +
		"  hint: correct the reserved local.vm_* runtime metadata in Image.pkr.hcl"
	if err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestPackerMapsInvalidArtifactOutputDiagnostic(t *testing.T) {
	cause := errors.New("ambiguous artifact stream")
	err := packerFailure("/build", &toolpacker.ArtifactError{Problem: toolpacker.ArtifactMultiple, Cause: cause})
	want := "image builder output is invalid\n" +
		"  build directory: /build\n" +
		"  problem: multiple-artifacts\n" +
		"  hint: inspect the Packer machine-readable artifact output"
	if err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestPackerBuildDecodesProbeMetadata(t *testing.T) {
	directory := buildDirectory(t)
	absDirectory, err := filepath.Abs(directory)
	if err != nil {
		t.Fatal(err)
	}
	client := packerdry.New(toolpacker.Artifact{})
	client.SetRecipe(absDirectory, toolpacker.Recipe{
		Format: "qcow2", Architecture: "x86_64", CPUs: 2, MemoryMiB: 2048,
		HasProbes: true, ProbeRegistration: `{"version":1,"readiness":{"provider":"http","port":8080}}`,
	})
	recipe, err := NewPackerWithClient(client).Inspect(t.Context(), directory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if recipe.Probes == nil || recipe.Probes.Readiness.Provider != "http" {
		t.Fatalf("recipe = %#v", recipe)
	}
}

func TestPackerBuildRejectsMalformedProbeMetadataAtomically(t *testing.T) {
	directory := buildDirectory(t)
	absDirectory, err := filepath.Abs(directory)
	if err != nil {
		t.Fatal(err)
	}
	client := packerdry.New(toolpacker.Artifact{})
	client.SetRecipe(absDirectory, toolpacker.Recipe{HasProbes: true, ProbeRegistration: "{bad"})
	recipe, err := NewPackerWithClient(client).Inspect(t.Context(), directory, nil)
	if err == nil || !strings.Contains(err.Error(), "local.vm_probes") || recipe.Probes != nil {
		t.Fatalf("recipe/error = %#v, %v", recipe, err)
	}
}

func TestCopyFilePreservesSparseAllocation(t *testing.T) {
	const logicalSize = int64(16 << 20)
	source := filepath.Join(t.TempDir(), "sparse-parent.qcow2")
	destination := filepath.Join(t.TempDir(), "prepared-parent.qcow2")
	file, err := os.OpenFile(source, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(logicalSize); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if _, err := file.WriteAt([]byte("begin"), 0); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if _, err := file.WriteAt([]byte("end"), logicalSize-3); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if err := copyFile(source, destination); err != nil {
		t.Fatal(err)
	}
	sourceData, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	destinationData, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(destinationData, sourceData) {
		t.Fatal("sparse copy changed the logical byte stream")
	}
	if sourceAllocated := allocatedBytes(t, source); sourceAllocated < logicalSize/8 {
		if destinationAllocated := allocatedBytes(t, destination); destinationAllocated >= logicalSize/8 {
			t.Fatalf("prepared parent allocation = %d bytes for %d-byte sparse source", destinationAllocated, logicalSize)
		}
	}
}

func allocatedBytes(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("file information for %q does not include allocated blocks", path)
	}
	return stat.Blocks * 512
}
