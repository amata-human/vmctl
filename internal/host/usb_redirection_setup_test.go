// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestExternalQEMUSetupInstallsUSBRedirectionRuntimeBeforeActivation(t *testing.T) {
	for _, family := range []struct{ name, runtimePackage string }{
		{"apt", "libusbredirparser1"}, {"dnf", "usbredir"}, {"yum", "usbredir"},
	} {
		t.Run(family.name, func(t *testing.T) {
			for _, source := range []string{"archive", "directory"} {
				t.Run(source, func(t *testing.T) {
					for _, mode := range []string{"plan", "apply", "skip-deps"} {
						t.Run(mode, func(t *testing.T) {
							var output bytes.Buffer
							manager, tools := testSetupManager(t, t.TempDir(), &output)
							if family.name != "apt" {
								tools.apt.SetAvailable(false)
								tools.dnf.available = family.name == "dnf"
								tools.yum.available = family.name == "yum"
							}
							if source == "archive" {
								manager.QEMUPrebuiltURL = "https://example.invalid/qemu.tar.gz"
								manager.QEMUPrebuiltSHA256 = strings.Repeat("b", 64)
							} else {
								manager.QEMURuntimePath = "/opt/qemu/runtime"
							}
							manager.QEMURuntimeBuildID = strings.Repeat("a", 64)
							installed := func(name string) bool {
								if family.name == "apt" {
									return tools.apt.Installed()[name]
								}
								client := tools.dnf
								if family.name == "yum" {
									client = tools.yum
								}
								for _, packages := range client.packages {
									for _, p := range packages {
										if p == name {
											return true
										}
									}
								}
								return false
							}
							calls := 0
							manager.InstallNative = func(context.Context) error {
								calls++
								if mode == "plan" {
									t.Fatal("dry-run plan activated a runtime")
								}
								if got := installed(family.runtimePackage); got != (mode == "apply") {
									t.Fatalf("USB runtime installed before activation = %t; mode = %s", got, mode)
								}
								return nil
							}
							if err := manager.Setup(t.Context(), SetupOptions{Apply: mode != "plan", SkipDeps: mode == "skip-deps"}); err != nil {
								t.Fatal(err)
							}
							wantCalls := 1
							if mode == "plan" {
								wantCalls = 0
							}
							if calls != wantCalls {
								t.Fatalf("runtime activation calls = %d, want %d", calls, wantCalls)
							}
							if mode != "skip-deps" && !strings.Contains(output.String(), family.runtimePackage) {
								t.Fatalf("setup plan omitted %q: %s", family.runtimePackage, output.String())
							}
							for _, buildPackage := range []string{"meson", "libusbredirparser-dev", "usbredir-devel"} {
								if installed(buildPackage) {
									t.Fatalf("external runtime installed source-build package %q", buildPackage)
								}
							}
							if mode != "apply" && (len(tools.apt.Actions()) != 0 || len(tools.dnf.packages) != 0 || len(tools.yum.packages) != 0) {
								t.Fatal("plan or skip-deps installed packages")
							}
						})
					}
				})
			}
		})
	}
}
