// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/hostcheck"
	hostcheckdry "github.com/NVIDIA/vmctl/internal/hostcheck/dryrun"
)

func availableCommands() []hostcheck.Check {
	return []hostcheck.Check{
		{Name: "qemu", Executable: "qemu-system-x86_64", Required: true, Available: true, Path: "/usr/bin/qemu-system-x86_64"},
		{Name: "qemu-arm64", Executable: "qemu-system-aarch64", Required: false, Available: true, Path: "/usr/bin/qemu-system-aarch64"},
		{Name: "qemu-img", Executable: "qemu-img", Required: true, Available: true, Path: "/usr/bin/qemu-img"},
		{Name: "ssh", Executable: "ssh", Required: true, Available: true, Path: "/usr/bin/ssh"},
		{Name: "scp", Executable: "scp", Required: true, Available: true, Path: "/usr/bin/scp"},
		{Name: "ip", Executable: "ip", Required: true, Available: true, Path: "/usr/bin/ip"},
		{Name: "unshare", Executable: "unshare", Required: true, Available: true, Path: "/usr/bin/unshare"},
		{Name: "nsenter", Executable: "nsenter", Required: true, Available: true, Path: "/usr/bin/nsenter"},
		{Name: "systemctl", Executable: "systemctl", Required: true, Available: true, Path: "/usr/bin/systemctl"},
		{Name: "wireguard", Executable: "wg", Required: true, Available: true, Path: "/usr/bin/wg"},
		{Name: "swtpm", Executable: "swtpm", Required: true, Available: true, Path: "/usr/bin/swtpm"},
		{Name: "swtpm_setup", Executable: "swtpm_setup", Required: true, Available: true, Path: "/usr/bin/swtpm_setup"},
		{Name: "swtpm-localca", Executable: "swtpm-localca", Candidates: hostcheck.SwtpmLocalCATools, Required: true, Available: true, Path: "/usr/bin/swtpm_localca"},
		{Name: "packer", Executable: "packer", Required: true, Available: true, Path: "/usr/bin/packer"},
	}
}

func TestMissingTPMToolsMakeHostUnready(t *testing.T) {
	for _, name := range []string{"swtpm", "swtpm_setup", "swtpm-localca"} {
		t.Run(name, func(t *testing.T) {
			commands := availableCommands()
			for index := range commands {
				if commands[index].Name == name {
					commands[index].Available, commands[index].Path = false, ""
				}
			}
			checks := requireChecks(t, testInspector(commands))
			if Ready(checks) {
				t.Fatalf("missing %s left host ready", name)
			}
			for _, check := range checks {
				if check.Name == name && (!check.Required || check.OK || !strings.Contains(check.Detail, "swtpm-tools") || !strings.Contains(check.Detail, "vm host setup --apply")) {
					t.Fatalf("%s check = %+v", name, check)
				}
			}
		})
	}
}

func testInspector(commands []hostcheck.Check) Inspector {
	return Inspector{
		GOOS: "linux", Commands: hostcheckdry.New(commands),
		Stat:   func(string) (os.FileInfo, error) { return nil, nil },
		Access: func(string, uint32) error { return nil },
	}
}

func requireChecks(t *testing.T, inspector Inspector) []Check {
	t.Helper()
	checks, err := inspector.Checks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return checks
}

func TestMissingPackerMakesHostUnready(t *testing.T) {
	commands := availableCommands()
	commands[len(commands)-1].Available, commands[len(commands)-1].Path = false, ""
	if Ready(requireChecks(t, testInspector(commands))) {
		t.Fatal("missing required Packer left host ready")
	}
}

func TestRootlessNamespaceToolsAreRequired(t *testing.T) {
	commands := availableCommands()
	for index := range commands {
		if commands[index].Name == "unshare" {
			commands[index].Available, commands[index].Path = false, ""
		}
	}
	if Ready(requireChecks(t, testInspector(commands))) {
		t.Fatal("host without unshare should not be ready")
	}
}

func TestInaccessibleDeviceIsNotReady(t *testing.T) {
	inspector := testInspector(availableCommands())
	inspector.Access = func(path string, _ uint32) error {
		if path == "/dev/vhost-vsock" {
			return os.ErrPermission
		}
		return nil
	}
	if Ready(requireChecks(t, inspector)) {
		t.Fatal("inaccessible vsock device should make host unready")
	}
}

func TestMissingKVMUsesSoftwareEmulationWithoutMakingHostUnready(t *testing.T) {
	inspector := testInspector(availableCommands())
	inspector.Stat = func(path string) (os.FileInfo, error) {
		if path == "/dev/kvm" {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
	checks := requireChecks(t, inspector)
	if !Ready(checks) {
		t.Fatal("missing optional KVM made host unready")
	}
	for _, check := range checks {
		if check.Name == "kvm" && (check.Required || check.OK || check.Detail != "/dev/kvm is unavailable") {
			t.Fatalf("KVM check = %#v", check)
		}
	}
}

func TestMissingRequiredToolIsNotReady(t *testing.T) {
	commands := availableCommands()
	for index := range commands {
		commands[index].Available, commands[index].Path = false, ""
	}
	if Ready(requireChecks(t, testInspector(commands))) {
		t.Fatal("missing QEMU tools should make host unready")
	}
}

func TestReadinessServiceReturnsReport(t *testing.T) {
	commands := availableCommands()
	service := ReadinessService{Inspector: testInspector(commands)}
	report, err := service.Inspect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Ready || len(report.Checks) != 17 || report.Checks[len(report.Checks)-1].Name != "packer" || !report.Checks[len(report.Checks)-1].OK || !report.Checks[len(report.Checks)-1].Required {
		t.Fatalf("readiness report = %#v", report)
	}
}

func TestReadinessServiceReportsMissingRequirementsExactly(t *testing.T) {
	commands := availableCommands()
	for index := range commands {
		commands[index].Available, commands[index].Path = false, ""
	}
	service := ReadinessService{Inspector: testInspector(commands)}
	report, err := service.Inspect(t.Context())
	const want = "host is not ready\n  required components: one or more checks shown above are missing\n  hint: install the required components and run 'vm doctor' again"
	if report.Ready || len(report.Checks) == 0 || err == nil || err.Error() != want {
		t.Fatalf("Inspect() = %#v, %q, want error %q", report, err, want)
	}
	var structured *diagnostic.Error
	if !errors.As(err, &structured) || structured.Code != diagnostic.CodeUnavailable {
		t.Fatalf("Inspect() diagnostic = %#v", structured)
	}
}

func TestReadinessServiceHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := NewReadinessService().Inspect(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Inspect() error = %v", err)
	}
}

func TestDoctorReportsMissingManagedPasst(t *testing.T) {
	inspector := testInspector(append(availableCommands(), hostcheck.Check{Name: "passt", Executable: "/usr/local/lib/vm/passt/2026_01_20.386b5f5/passt", Required: true}))
	checks := requireChecks(t, inspector)
	if Ready(checks) {
		t.Fatal("doctor accepted missing managed passt")
	}
	for _, check := range checks {
		if check.Name == "passt" {
			want := "required managed passt missing: /usr/local/lib/vm/passt/2026_01_20.386b5f5/passt; run 'sudo vm host setup --apply'"
			if check.OK || check.Detail != want {
				t.Fatalf("passt check = %+v", check)
			}
			return
		}
	}
	t.Fatal("missing passt diagnostic")
}
