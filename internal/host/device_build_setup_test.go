// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/gotoolchain"
	"github.com/NVIDIA/vmctl/internal/hostcheck"
)

func TestDeviceBuildSetupPlansWithoutInstalling(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	manager.InstallGo = func(context.Context) error { t.Fatal("read-only setup installed Go"); return nil }
	if err := manager.Setup(t.Context(), SetupOptions{DeviceBuilds: true}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Device build Go toolchain: " + gotoolchain.Root + " (Go " + gotoolchain.Version + ")\n",
		"Device build dependencies: build-essential\n",
		"Re-run with `sudo vm host setup --apply --device-builds`",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("plan missing %q:\n%s", want, stdout.String())
		}
	}
	if len(tools.apt.Actions()) != 0 {
		t.Fatal("read-only setup installed packages")
	}
}

func TestDeviceBuildSetupIsOptInAndHonorsSkipDeps(t *testing.T) {
	for _, tc := range []struct {
		name          string
		builds, skip  bool
		installations int
	}{
		{"ordinary", false, false, 0}, {"device builds", true, false, 1}, {"device builds existing prerequisites", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, tools := testSetupManager(t, t.TempDir(), &stdout)
			installations := 0
			manager.InstallGo = func(context.Context) error { installations++; return nil }
			if err := manager.Setup(t.Context(), SetupOptions{Apply: true, DeviceBuilds: tc.builds, SkipDeps: tc.skip}); err != nil {
				t.Fatal(err)
			}
			if installations != tc.installations {
				t.Fatalf("Go installations = %d", installations)
			}
			compiler := tools.apt.Installed()["build-essential"]
			// Runtime setup always builds the required managed passt.
			if compiler != !tc.skip {
				t.Fatalf("build-essential installed=%v: %v", compiler, tools.apt.Actions())
			}
		})
	}
}

func TestDeviceBuildSetupFailureStopsSetup(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("download failed")
	manager.InstallGo = func(context.Context) error { return cause }
	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true, DeviceBuilds: true}); !errors.Is(err, cause) {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(stdout.String(), "Host setup complete") {
		t.Fatal("failed setup reported success")
	}
}

func TestDoctorReportsDeviceBuildToolsAndExpectedGo(t *testing.T) {
	expected := "device builds expect go" + gotoolchain.Version
	onPath := append(availableCommands(), hostcheck.Check{Name: "cc", Executable: "cc", Available: true, Path: "/usr/bin/cc"}, hostcheck.Check{Name: "go", Executable: "go", Available: true, Path: "/usr/bin/go"})
	missing := append(availableCommands(), hostcheck.Check{Name: "cc", Executable: "cc"}, hostcheck.Check{Name: "go", Executable: "go"})
	for _, tc := range []struct {
		name     string
		commands []hostcheck.Check
		managed  string
		ok       bool
		detail   string
	}{
		{"managed", missing, "/usr/local/lib/vm/go/current/go/bin/go", true, "/usr/local/lib/vm/go/current/go/bin/go reports go1.99.0; " + expected},
		{"path", onPath, "", true, "/usr/bin/go reports go1.99.0; " + expected},
		{"missing", missing, "", false, "go not found on PATH; to build devices, run 'sudo vm host setup --apply --device-builds'; " + expected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inspector := testInspector(tc.commands)
			inspector.ManagedGo = func() (string, error) { return tc.managed, nil }
			inspector.GoVersion = func(context.Context, string) (string, error) { return "go1.99.0", nil }
			checks := requireChecks(t, inspector)
			if !Ready(checks) {
				t.Fatal("optional device build tools made the host unready")
			}
			for _, check := range checks {
				if check.Name == "go" && (check.Required || check.OK != tc.ok || check.Detail != tc.detail) {
					t.Fatalf("go check = %+v, want ok=%v detail %q", check, tc.ok, tc.detail)
				}
				if check.Name == "cc" && !check.OK && check.Detail != "cc not found on PATH; to build devices, run 'sudo vm host setup --apply --device-builds'" {
					t.Fatalf("cc check = %+v", check)
				}
			}
		})
	}
}
