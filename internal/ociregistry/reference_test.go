// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"strings"
	"testing"
)

func TestParseReferenceRequiresExplicitRegistryAndRejectsPushDigest(t *testing.T) {
	tests := []struct {
		raw  string
		push bool
		ok   bool
	}{
		{"registry.example.com/team/image:v1", true, true},
		{"registry.example.com/team/image@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false, true},
		{"127.0.0.1:5000/team/image:v1", true, true},
		{"team/image:v1", true, false},
		{"registry.example.com/team/image", true, true},
		{"registry.example.com/team/image", false, true},
		{"registry.example.com/team/image@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true, false},
	}
	for _, test := range tests {
		t.Run(test.raw, func(t *testing.T) {
			_, err := ParseReference(test.raw, test.push)
			if (err == nil) != test.ok {
				t.Fatalf("ParseReference(%q, %v) error = %v", test.raw, test.push, err)
			}
		})
	}
}

func TestParseReferenceDefaultsTagToLatest(t *testing.T) {
	for _, push := range []bool{false, true} {
		reference, err := ParseReference("registry.example.com/team/image", push)
		if err != nil {
			t.Fatalf("ParseReference() error = %v", err)
		}
		if got, want := reference.Name(), "registry.example.com/team/image:latest"; got != want {
			t.Fatalf("ParseReference().Name() = %q, want %q", got, want)
		}
	}
}

func TestParseReferenceUsesConfiguredDefaultRegistry(t *testing.T) {
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "default registry and tag", raw: "team/image", want: "registry.example.com/team/image:latest"},
		{name: "default registry with explicit tag", raw: "team/image:v1", want: "registry.example.com/team/image:v1"},
		{name: "default registry with explicit digest", raw: "team/image@" + digest, want: "registry.example.com/team/image@" + digest},
		{name: "explicit registry wins", raw: "other.example.com/team/image", want: "other.example.com/team/image:latest"},
	} {
		t.Run(test.name, func(t *testing.T) {
			reference, err := ParseReferenceWithDefaultRegistry(test.raw, false, "registry.example.com")
			if err != nil {
				t.Fatalf("ParseReferenceWithDefaultRegistry() error = %v", err)
			}
			if got := reference.Name(); got != test.want {
				t.Fatalf("ParseReferenceWithDefaultRegistry().Name() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestParseReferenceReturnsMalformedRegistryHostError(t *testing.T) {
	_, err := ParseReference("[::1:5000/team/image:v1", false)
	if err == nil || !strings.Contains(err.Error(), "parse registry host") {
		t.Fatalf("ParseReference() error = %v, want registry host parser error", err)
	}
}

func TestLocalNameUsesFinalRepositoryComponent(t *testing.T) {
	reference, err := ParseReference("registry.example.com/team/nested/ubuntu-vm:v1", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := LocalName(reference); got != "ubuntu-vm" {
		t.Fatalf("LocalName = %q", got)
	}
}
