// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestRegistryImageReferenceClassification(t *testing.T) {
	digest := "registry.example/team/node@sha256:" + strings.Repeat("a", 64)
	for _, test := range []struct {
		raw, canonical string
		build          bool
	}{
		{raw: "node"},
		{raw: "team/node:v1"},
		{raw: "sha256:" + strings.Repeat("b", 64)},
		{raw: "team/node", build: true},
		{raw: "registry.example/team/node", canonical: "registry.example/team/node:latest"},
		{raw: "registry.example/team/node:v1", canonical: "registry.example/team/node:v1", build: true},
		{raw: "localhost:5000/team/node", canonical: "localhost:5000/team/node:latest"},
		{raw: "127.0.0.1:5000/team/node:v1", canonical: "127.0.0.1:5000/team/node:v1"},
		{raw: "[::1]:5000/team/node:v1", canonical: "[::1]:5000/team/node:v1"},
		{raw: digest, canonical: digest},
	} {
		t.Run(test.raw, func(t *testing.T) {
			reference, registry, err := RegistryImageReference(test.raw, test.build)
			if err != nil {
				t.Fatal(err)
			}
			if registry != (test.canonical != "") {
				t.Fatalf("registry = %v, want canonical %q", registry, test.canonical)
			}
			if !registry {
				if reference != nil {
					t.Fatalf("local image classified as registry reference: %s", reference.Name())
				}
				return
			}
			if reference == nil || reference.Name() != test.canonical {
				t.Fatalf("reference = %v, want %s", reference, test.canonical)
			}
		})
	}
}

func TestRegistryImageReferenceRejectsMalformedReferences(t *testing.T) {
	for _, raw := range []string{
		"", "node name", "registry.example/team/node name", "registry.example/team/node\x00",
		"https://registry.example/team/node", "registry.example:invalid/team/node",
		"registry.example/UPPERCASE", "registry.example/team/node@sha256:bad",
		"[not-an-ip]:5000/team/node", "registry:5000/team/node",
	} {
		t.Run(raw, func(t *testing.T) {
			_, _, err := RegistryImageReference(raw, false)
			var detail *diagnostic.Error
			if !errors.As(err, &detail) || detail.Code != diagnostic.CodeInvalidInput || detail.Cause == nil {
				t.Fatalf("error = %v, want classified parse error with cause", err)
			}
		})
	}
}

func TestRegistryImageReferenceDiagnostics(t *testing.T) {
	digest := "registry.example/team/node@sha256:" + strings.Repeat("a", 64)
	for _, test := range []struct {
		raw, want string
		build     bool
	}{
		{
			raw: "registry.example/team/node name",
			want: "stack image reference is invalid\n" +
				"  image reference: registry.example/team/node name\n" +
				"  system error: image reference is empty or contains whitespace or a NUL byte",
		},
		{
			raw: "https://registry.example/team/node",
			want: "stack image reference is invalid\n" +
				"  image reference: https://registry.example/team/node\n" +
				"  system error: image reference must not include a URL scheme",
		},
		{
			raw: digest, build: true,
			want: "stack image build output must use a tag\n" +
				"  image reference: " + digest + "\n" +
				"  hint: use a registry tag for image.tag; digest references are supported only for image-only VMs",
		},
	} {
		t.Run(test.raw, func(t *testing.T) {
			_, _, err := RegistryImageReference(test.raw, test.build)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
		})
	}
}
