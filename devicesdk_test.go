// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmctl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

// The SDK module identity must match the public repository so external devices
// can import the same packages as checkout builds.
func TestDeviceSDKUsesPublicModulePath(t *testing.T) {
	const expected = "github.com/NVIDIA/vmctl"
	if ModulePath != expected {
		t.Fatalf("SDK module path = %q, want %q", ModulePath, expected)
	}
	sdk, err := EmbeddedDeviceSDK()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(sdk.Files["go.mod"]), "module "+expected+"\n") {
		t.Fatalf("embedded SDK has unexpected module declaration: %s", sdk.Files["go.mod"])
	}
}

// The embedded SDK must be exactly what devices link: every vmctl package in
// the public SDK packages' import closure, and nothing else or from other modules.
func TestDeviceSDKIsThePublicImportClosure(t *testing.T) {
	sdk, err := EmbeddedDeviceSDK()
	if err != nil {
		t.Fatal(err)
	}
	listed, err := subprocess.Output(t.Context(), subprocess.Spec{Operation: "list device SDK closure", Executable: "go",
		Arguments:   []string{"list", "-buildvcs=false", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./pkg/device/native", "./pkg/device/firmware"},
		Environment: []string{"CGO_ENABLED=1"}, CaptureOutput: true})
	if err != nil {
		t.Fatal(err)
	}
	closure := slices.Sorted(slices.Values(strings.Fields(string(listed))))
	if !slices.Equal(closure, sdk.Packages) {
		t.Fatalf("public SDK closure differs from the embedded SDK\nclosure:  %v\nembedded: %v", closure, sdk.Packages)
	}
}

// The materialized module must compile on its own, without this module.
func TestDeviceSDKBuildsAsStandaloneModule(t *testing.T) {
	sdk, err := EmbeddedDeviceSDK()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sdk.Hash, "sha256:") || len(sdk.Hash) != 71 {
		t.Fatalf("hash=%q", sdk.Hash)
	}
	directory := t.TempDir()
	for name, data := range sdk.Files {
		if strings.HasSuffix(name, "_test.go") {
			t.Fatalf("embedded test file %s", name)
		}
		if err := os.MkdirAll(filepath.Join(directory, filepath.Dir(name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := subprocess.Run(t.Context(), subprocess.Spec{Operation: "build standalone device SDK", Executable: "go",
		Arguments: []string{"build", "-buildvcs=false", "./..."}, Directory: directory,
		Environment: []string{"CGO_ENABLED=1", "GOWORK=off", "GOFLAGS=-mod=mod"}, CaptureOutput: true}); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceSDKIncludesFirmwareStore(t *testing.T) {
	sdk, err := EmbeddedDeviceSDK()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sdk.Packages, ModulePath+"/pkg/device/firmware") {
		t.Fatal("embedded SDK is missing the public firmware store used by native devices")
	}
}
