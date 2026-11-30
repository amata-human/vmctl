// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestSetupNativeArchitecture(t *testing.T) {
	for _, development := range []bool{false, true} {
		for _, apply := range []bool{false, true} {
			name := "production"
			if development {
				name = "development"
			}
			if apply {
				name += "/apply"
			} else {
				name += "/report"
			}
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				var stdout bytes.Buffer
				manager, tools := testSetupManager(t, root, &stdout)
				if err := manager.Setup(t.Context(), SetupOptions{Apply: apply, Development: development}); err != nil {
					t.Fatal(err)
				}
				if !apply {
					if !strings.Contains(stdout.String(), "No changes made") || len(tools.apt.Actions()) != 0 || len(tools.repository.Actions()) != 0 {
						t.Fatalf("report mutated dependencies: output %q, apt %#v, repository %#v", stdout.String(), tools.apt.Actions(), tools.repository.Actions())
					}
					return
				}
				repository := tools.repository.Configured()["hashicorp"]
				if repository.Architecture != runtime.GOARCH {
					t.Fatalf("repository architecture = %q, want %q", repository.Architecture, runtime.GOARCH)
				}
				document, err := repository.SourceDocument()
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(document, "\nArchitectures: "+runtime.GOARCH+"\n") {
					t.Fatalf("repository source targets the wrong architecture: %q", document)
				}
				if !tools.apt.Installed()["packer"] || tools.udev.Reloads() != 1 || !tools.modules.Loaded()["vhost_vsock"] {
					t.Fatalf("incomplete setup: packages %#v, udev reloads %d, modules %#v", tools.apt.Installed(), tools.udev.Reloads(), tools.modules.Loaded())
				}
				if !development {
					if _, err := os.Stat(filepath.Join(root, "usr/local/bin/vm")); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestSetupRejectsUnsupportedArchitectureBeforeMutation(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	manager.GOARCH = "riscv64"
	err := manager.Setup(t.Context(), SetupOptions{Apply: true})
	want := "automatic host setup is not supported on this architecture\n" +
		"  expected architecture: amd64 or arm64\n" +
		"  observed architecture: riscv64"
	if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
	if len(tools.apt.Actions()) != 0 || len(tools.repository.Actions()) != 0 || len(tools.udev.Actions()) != 0 || stdout.Len() != 0 {
		t.Fatalf("unsupported setup mutated the host: output %q, apt %#v, repository %#v, udev %#v", stdout.String(), tools.apt.Actions(), tools.repository.Actions(), tools.udev.Actions())
	}
}
