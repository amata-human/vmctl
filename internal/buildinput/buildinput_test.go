// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package buildinput

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCalculateCanonicalInputsAndParentOutput(t *testing.T) {
	directory := t.TempDir()
	writeBuildInput(t, directory, "provision.sh", "provision", 0o755)
	writeBuildInput(t, directory, "Image.pkr.hcl", "recipe", 0o600)
	writeBuildInput(t, directory, "packer-manifest.json", "generated", 0o600)
	writeBuildInput(t, directory, "assets/packer-manifest.json", "generated", 0o600)
	writeBuildInput(t, directory, "output/disk.qcow2", "generated", 0o600)
	parent := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	metadata, err := Calculate(t.Context(), Request{
		Sources: []Source{{
			Kind: "file", Root: directory, Path: directory,
			ExcludeDirectories: []string{"output"}, ExcludeFiles: []string{"packer-manifest.json"},
		}},
		Arguments: map[string]string{"RELEASE": "stable"}, ParentOutputHash: parent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Hash == "" || metadata.Manifest.ParentOutputHash != parent || len(metadata.Manifest.Inputs) != 2 || len(metadata.Manifest.Arguments) != 1 {
		t.Fatalf("metadata = %#v", metadata)
	}
	if metadata.Manifest.Inputs[0].Path != "Image.pkr.hcl" || metadata.Manifest.Inputs[1].Path != "provision.sh" || metadata.Manifest.Inputs[1].Mode != "0755" {
		t.Fatalf("inputs = %#v", metadata.Manifest.Inputs)
	}
	if metadata.Manifest.Arguments[0].Name != "RELEASE" || metadata.Manifest.Arguments[0].Hash == "stable" {
		t.Fatalf("arguments = %#v", metadata.Manifest.Arguments)
	}
	if err := Validate(metadata); err != nil {
		t.Fatal(err)
	}
}

func TestCalculateIsStableAcrossSourceOrderAndChangesWithInputs(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	writeBuildInput(t, first, "a", "a", 0o600)
	writeBuildInput(t, second, "b", "b", 0o600)
	sources := []Source{{Kind: "file", Root: root, Path: first}, {Kind: "file", Root: root, Path: second}}
	before, err := Calculate(t.Context(), Request{Sources: sources})
	if err != nil {
		t.Fatal(err)
	}
	reversed, err := Calculate(t.Context(), Request{Sources: []Source{sources[1], sources[0]}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, reversed) {
		t.Fatalf("source order changed metadata: %#v / %#v", before, reversed)
	}
	writeBuildInput(t, second, "b", "changed", 0o600)
	after, err := Calculate(t.Context(), Request{Sources: sources})
	if err != nil {
		t.Fatal(err)
	}
	if after.Hash == before.Hash {
		t.Fatal("file content change did not change build input hash")
	}
}

func TestCalculateRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	writeBuildInput(t, root, "target", "content", 0o600)
	if err := os.Symlink("target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Calculate(t.Context(), Request{Sources: []Source{{Kind: "file", Root: root, Path: root}}}); err == nil {
		t.Fatal("Calculate() accepted a symbolic link")
	}
}

func writeBuildInput(t *testing.T, root, relative, content string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// Image builds pass no additional hash; their canonical manifests, and so
// their cache keys, must be unchanged by the optional field.
func TestAdditionalHashIsOptionalAndKeyed(t *testing.T) {
	directory := t.TempDir()
	writeBuildInput(t, directory, "Image.pkr.hcl", "recipe", 0o600)
	request := Request{Sources: []Source{{Kind: "file", Root: directory, Path: directory}}}
	image, err := Calculate(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(image.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "additionalHash") {
		t.Fatalf("empty additional hash changed the canonical manifest: %s", encoded)
	}
	request.AdditionalHash = "sha256:" + strings.Repeat("b", 64)
	device, err := Calculate(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if device.Hash == image.Hash || device.Manifest.AdditionalHash != request.AdditionalHash || Validate(device) != nil {
		t.Fatalf("additional hash was not part of the key: %#v", device)
	}
	request.AdditionalHash = "not-a-digest"
	if _, err := Calculate(t.Context(), request); err == nil {
		t.Fatal("accepted an invalid additional hash")
	}
}
