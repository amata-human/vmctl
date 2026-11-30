// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	"github.com/NVIDIA/vmctl/internal/nativeqemu"
)

func TestNativeSetupPlansWithoutInstalling(t *testing.T) {
	var stdout bytes.Buffer
	root := t.TempDir()
	manager, tools := testSetupManager(t, root, &stdout)
	manager.InstallNative = func(context.Context) error { t.Fatal("read-only setup installed native QEMU"); return nil }
	if err := manager.Setup(t.Context(), SetupOptions{NativeDevices: true}); err != nil {
		t.Fatal(err)
	}
	want := "Native QEMU: " + nativeqemu.Root + " (build " + native.BuildID() + ")\nNative QEMU build dependencies: " + strings.Join(nativeQEMUPackages, " ") + "\n"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("plan = %q", stdout.String())
	}
	if len(tools.apt.Actions()) != 0 {
		t.Fatal("read-only setup installed packages")
	}
	if _, err := os.Stat(filepath.Join(root, nativeqemu.Root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only setup created runtime: %v", err)
	}
}

func TestManagedSetupIsDefaultAndHonorsSkipDeps(t *testing.T) {
	for _, tc := range []struct {
		name         string
		native, skip bool
		calls        int
	}{
		{"ordinary", false, false, 1}, {"native", true, false, 1}, {"native existing prerequisites", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, tools := testSetupManager(t, t.TempDir(), &stdout)
			calls := 0
			manager.InstallNative = func(context.Context) error { calls++; return nil }
			if err := manager.Setup(t.Context(), SetupOptions{Apply: true, NativeDevices: tc.native, SkipDeps: tc.skip}); err != nil {
				t.Fatal(err)
			}
			if calls != tc.calls {
				t.Fatalf("native installations = %d", calls)
			}
			actions := tools.apt.Actions()
			if tc.skip && len(actions) != 0 {
				t.Fatalf("skip-deps installed packages: %v", actions)
			}
			if tc.native && !tc.skip && !tools.apt.Installed()["meson"] {
				t.Fatalf("build prerequisites missing: %v", actions)
			}
			if tc.native && !tc.skip && !tools.apt.Installed()["bzip2"] {
				t.Fatalf("bzip2 build prerequisite missing: %v", actions)
			}
			if tc.native && !tc.skip {
				for _, name := range []string{"python3-pip", "python3-wheel", "python3-setuptools"} {
					if !tools.apt.Installed()[name] {
						t.Errorf("QEMU Python build prerequisite missing: %s", name)
					}
				}
			}
			if !tc.skip && !tools.apt.Installed()["meson"] {
				t.Fatalf("ordinary setup omitted compiler dependencies: %v", actions)
			}
		})
	}
}

func TestNativeSetupFailureStopsBeforeInstallingExecutable(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("native build failed")
	manager.InstallNative = func(context.Context) error { return cause }
	err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true, NativeDevices: true})
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(stdout.String(), "Host setup complete") {
		t.Fatal("failed setup reported success")
	}
	if _, err := os.Stat(filepath.Join(root, "usr/local/bin/vm")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed setup installed executable: %v", err)
	}
}

func TestNativeSetupRequiresRootBeforeBuilding(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	manager.EffectiveUID = func() int { return 1000 }
	manager.InstallNative = func(context.Context) error { t.Fatal("unprivileged build"); return nil }
	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true, NativeDevices: true}); err == nil {
		t.Fatal("unprivileged setup succeeded")
	}
}

func TestPreinstalledSetupSkipsCompilerDependenciesAndInstallsOnce(t *testing.T) {
	var output bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &output)
	manager.QEMURuntimePath = "/opt/qemu/runtime"
	manager.QEMURuntimeBuildID = strings.Repeat("a", 64)
	calls := 0
	manager.InstallNative = func(context.Context) error { calls++; return nil }
	if err := manager.Setup(t.Context(), SetupOptions{Apply: true}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("runtime installations = %d", calls)
	}
	if tools.apt.Installed()["meson"] {
		t.Fatal("preinstalled runtime installed compiler dependencies")
	}
	if strings.Contains(output.String(), "Native QEMU build dependencies:") {
		t.Fatal("preinstalled runtime advertised a source build")
	}
}
