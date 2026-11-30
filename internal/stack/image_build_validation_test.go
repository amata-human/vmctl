// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestValidateImageBuildsChecksOnlySelectedBuilds(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "Image.pkr.hcl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	config := Config{Version: FormatVersionV7, Name: "demo", VMs: map[string]VMConfig{
		"ready":   {Image: "ready", ImageBuild: &VMImageBuildConfig{Path: directory}},
		"missing": {Image: "missing", ImageBuild: &VMImageBuildConfig{Path: filepath.Join(directory, "absent")}},
	}}
	if err := config.ValidateImageBuilds(nil); err != nil {
		t.Fatalf("empty selection must not inspect source: %v", err)
	}
	if err := config.ValidateImageBuilds([]string{"ready", "ready"}); err != nil {
		t.Fatalf("selected valid build failed: %v", err)
	}
	err := config.ValidateImageBuilds([]string{"missing"})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing selected directory = %v, want preserved filesystem error", err)
	}
}

func TestValidateImageBuildsMissingEntrypointDiagnostic(t *testing.T) {
	directory := t.TempDir()
	entrypoint := filepath.Join(directory, "Image.pkr.hcl")
	config := Config{Version: FormatVersionV7, Name: "demo", VMs: map[string]VMConfig{
		"node": {Image: "registry.example/team/node:latest", ImageBuild: &VMImageBuildConfig{Path: directory}},
	}}
	err := config.ValidateImageBuilds([]string{"registry.example/team/node:latest"})
	want := "stack image build source is unavailable\n" +
		"  stack: demo\n  image: registry.example/team/node:latest\n" +
		"  expected build directory: " + directory + "\n" +
		fmt.Sprintf("  problem: image %q build entrypoint %q: stat %s: no such file or directory\n", "registry.example/team/node:latest", entrypoint, entrypoint) +
		"  hint: restore the build directory and Image.pkr.hcl before running 'vm stack build' or 'vm stack up --build'"
	var detail *diagnostic.Error
	var pathError *os.PathError
	if !errors.As(err, &detail) || detail.Code != diagnostic.CodeNotFound || !errors.Is(err, os.ErrNotExist) ||
		!errors.As(err, &pathError) || pathError.Path != entrypoint || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestValidateImageBuildsUnknownBuildDiagnostic(t *testing.T) {
	err := (Config{Name: "demo"}).ValidateImageBuilds([]string{"not-declared"})
	want := "stack image build is not declared\n  stack: demo\n  image: not-declared\n" +
		"  hint: select an image with a declared build recipe"
	var detail *diagnostic.Error
	if !errors.As(err, &detail) || detail.Code != diagnostic.CodeNotFound || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestValidateImageBuildsRejectsWrongSourceTypes(t *testing.T) {
	for _, test := range []struct{ name, problem string }{
		{"directory is a file", "build directory %q is not a directory"},
		{"entrypoint is a directory", "build entrypoint %q is not a file"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			expected := filepath.Join(directory, "Image.pkr.hcl")
			if test.name == "directory is a file" {
				directory = filepath.Join(directory, "source-file")
				expected = directory
				if err := os.WriteFile(directory, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(expected, 0o700); err != nil {
				t.Fatal(err)
			}
			config := Config{Version: FormatVersionV7, Name: "demo", VMs: map[string]VMConfig{
				"node": {Image: "node", ImageBuild: &VMImageBuildConfig{Path: directory}},
			}}
			err := config.ValidateImageBuilds([]string{"node"})
			want := "stack image build source is unavailable\n  stack: demo\n  image: node\n" +
				"  expected build directory: " + directory + "\n" +
				"  problem: image \"node\" " + fmt.Sprintf(test.problem, expected) + "\n" +
				"  hint: restore the build directory and Image.pkr.hcl before running 'vm stack build' or 'vm stack up --build'"
			var detail *diagnostic.Error
			if !errors.As(err, &detail) || detail.Code != diagnostic.CodeInvalidInput || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
		})
	}
}
