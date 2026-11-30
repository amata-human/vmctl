// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/host"
)

type fakeHostSetup struct {
	installed     bool
	buildTools    bool
	nativeDevices bool
	acceptAll     bool
	setup         host.SetupOptions
	depsCalls     int
	setups        int
	err           error
}

type fakeHostReadiness struct {
	report host.ReadinessReport
	err    error
}

func (f fakeHostReadiness) Inspect(context.Context) (host.ReadinessReport, error) {
	return f.report, f.err
}

func (f *fakeHostSetup) DependenciesWithNativeDevices(_ context.Context, boolValue, buildTools, nativeDevices, acceptAll bool) error {
	f.depsCalls++
	f.installed = boolValue
	f.buildTools = buildTools
	f.nativeDevices = nativeDevices
	f.acceptAll = acceptAll
	return f.err
}

func (f *fakeHostSetup) Setup(_ context.Context, options host.SetupOptions) error {
	f.setups++
	f.setup = options
	return f.err
}

func TestHostCommandClassifiesUnexpectedBackendError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	backend := &fakeHostSetup{err: diagnostic.WithRelated(
		fmt.Errorf("inspect custom backend: %w", errors.New("protocol response 57")),
		&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "cleanup failed"},
	)}
	c := newTestCLI(&stdout, &stderr)
	c.HostSetup = backend

	if code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "host", "deps"}); code != 1 {
		t.Fatalf("Run() code = %d, want 1", code)
	}
	want := "vm: inspect custom backend: protocol response 57\n  command: vm host deps\n  system error: inspect custom backend: protocol response 57\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestSecondaryInvalidInputFailureDoesNotChangeOperationalExitCode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	primary := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host backend is unavailable"}
	secondary := &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "cleanup input was invalid"}
	c := newTestCLI(&stdout, &stderr)
	c.HostSetup = &fakeHostSetup{err: diagnostic.WithRelated(primary, secondary)}

	if code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "host", "deps"}); code != 1 {
		t.Fatalf("Run() code = %d, want operational status 1", code)
	}
	if got, want := stderr.String(), "vm: host backend is unavailable\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestHostDepsAndSetupDispatch(t *testing.T) {
	var stdout, stderr bytes.Buffer
	backend := &fakeHostSetup{}
	c := newTestCLI(&stdout, &stderr)
	c.HostSetup = backend
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"host", "deps", "--install", "--build-tools", "--native-devices", "--accept-all"}); code != 0 {
		t.Fatalf("host deps code = %d, stderr = %q", code, stderr.String())
	}
	if backend.depsCalls != 1 || !backend.installed || !backend.buildTools || !backend.nativeDevices || !backend.acceptAll {
		t.Fatalf("dependency calls = %d, installed = %t, build tools = %t, native devices = %t", backend.depsCalls, backend.installed, backend.buildTools, backend.nativeDevices)
	}
	if code := c.Run(t.Context(), []string{"host", "setup", "--apply", "--development", "--skip-deps", "--native-devices", "--accept-all", "--user-id", "1234"}); code != 0 {
		t.Fatalf("host setup code = %d, stderr = %q", code, stderr.String())
	}
	if backend.setups != 1 || !backend.setup.Apply || !backend.setup.Development || !backend.setup.SkipDeps || !backend.setup.NativeDevices || !backend.setup.AcceptAll || backend.setup.UserID != 1234 {
		t.Fatalf("setup options = %#v", backend.setup)
	}
}

func TestDoctorRendersServiceReportAndDiagnostic(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.HostReadiness = fakeHostReadiness{
		report: host.ReadinessReport{Checks: []host.Check{
			{Name: "linux", Required: true, OK: true, Detail: "host operating system is linux"},
			{Name: "packer", Required: true, Detail: "packer not found on PATH"},
		}},
		err: &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "host is not ready",
			Fields: []diagnostic.Field{{Label: "required components", Value: "one or more checks shown above are missing"}},
			Hint:   "install the required components and run 'vm doctor' again",
		},
	}
	if code := c.Run(t.Context(), []string{"doctor"}); code != 1 {
		t.Fatalf("doctor code = %d", code)
	}
	wantOutput := "linux      ok       required host operating system is linux\npacker     missing  required packer not found on PATH\n"
	if stdout.String() != wantOutput {
		t.Fatalf("doctor stdout = %q, want %q", stdout.String(), wantOutput)
	}
	wantError := "vm: host is not ready\n  required components: one or more checks shown above are missing\n  hint: install the required components and run 'vm doctor' again\n"
	if stderr.String() != wantError {
		t.Fatalf("doctor stderr = %q, want %q", stderr.String(), wantError)
	}
}

func TestDoctorDelegatesSuccessfulInspection(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.HostReadiness = fakeHostReadiness{report: host.ReadinessReport{
		Ready:  true,
		Checks: []host.Check{{Name: "linux", Required: true, OK: true, Detail: "host operating system is linux"}},
	}}
	if code := c.Run(t.Context(), []string{"doctor"}); code != 0 {
		t.Fatalf("doctor code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "linux      ok       required host operating system is linux\n" || stderr.Len() != 0 {
		t.Fatalf("doctor output = %q, stderr = %q", stdout.String(), stderr.String())
	}
}
