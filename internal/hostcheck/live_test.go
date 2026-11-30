// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package hostcheck

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestInspectRequiresOnlyHostQEMUArchitecture(t *testing.T) {
	for _, test := range []struct {
		host         string
		requiredQEMU string
	}{
		{host: "amd64", requiredQEMU: "qemu"},
		{host: "arm64", requiredQEMU: "qemu-arm64"},
	} {
		t.Run(test.host, func(t *testing.T) {
			client := NewLive()
			client.HostArchitecture = test.host
			client.lookPath = func(name string) (string, error) {
				if name == "qemu-system-x86_64" || name == "qemu-system-aarch64" {
					return "", exec.ErrNotFound
				}
				return "/usr/bin/" + name, nil
			}
			checks, err := client.Inspect()
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range checks[:2] {
				if check.Required != (check.Name == test.requiredQEMU) {
					t.Fatalf("QEMU check = %#v, required host check %q", check, test.requiredQEMU)
				}
				if check.Available {
					t.Fatalf("QEMU availability = %#v", check)
				}
			}
		})
	}
}

func TestInspectDoesNotAcceptDistroPasstAsManagedDependency(t *testing.T) {
	client := NewLive()
	client.lookPath = func(name string) (string, error) {
		if name == "/usr/local/lib/vm/passt/2026_01_20.386b5f5/passt" {
			return "", &os.PathError{Op: "stat", Path: name, Err: os.ErrNotExist}
		}
		return "/usr/bin/" + name, nil
	}
	checks, err := client.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		if check.Name == "passt" {
			if !check.Required || check.Available {
				t.Fatalf("distro passt satisfied managed dependency: %+v", check)
			}
			return
		}
	}
	t.Fatal("missing required passt check")
}

func TestInspectRequiresTPMToolsAndFindsLocalCAOffPath(t *testing.T) {
	for _, test := range []struct {
		name      string
		present   string
		available bool
	}{
		{name: "debian library path", present: "/usr/lib/x86_64-linux-gnu/swtpm/swtpm-localca", available: true},
		{name: "bin path", present: "/usr/bin/swtpm_localca", available: true},
		{name: "missing", available: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := NewLive()
			client.lookPath = func(name string) (string, error) {
				if strings.HasPrefix(name, "/") {
					if name == test.present {
						return name, nil
					}
					return "", &os.PathError{Op: "stat", Path: name, Err: os.ErrNotExist}
				}
				if name == "swtpm-localca" {
					t.Fatal("swtpm-localca was looked up on PATH instead of its install paths")
				}
				return "/usr/bin/" + name, nil
			}
			checks, err := client.Inspect()
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]Check{}
			for _, check := range checks {
				found[check.Name] = check
			}
			for _, name := range []string{"swtpm", "swtpm_setup", "swtpm-localca"} {
				if !found[name].Required {
					t.Fatalf("%s check is not required: %+v", name, found[name])
				}
			}
			if localCA := found["swtpm-localca"]; localCA.Available != test.available || (test.available && localCA.Path != test.present) {
				t.Fatalf("swtpm-localca check = %+v", localCA)
			}
		})
	}
}
