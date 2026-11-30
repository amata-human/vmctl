// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"testing"

	"github.com/NVIDIA/vmctl/internal/vmd"
)

type fakeDaemonSetup struct {
	called          bool
	uninstallCalled bool
	result          vmd.SetupResult
	uninstallResult vmd.UninstallResult
	err             error
}

func (f *fakeDaemonSetup) Uninstall(context.Context) (vmd.UninstallResult, error) {
	f.uninstallCalled = true
	return f.uninstallResult, f.err
}

func (f *fakeDaemonSetup) Install(context.Context) (vmd.SetupResult, error) {
	f.called = true
	return f.result, f.err
}

func TestSetupUninstallCommandRemovesUserDaemon(t *testing.T) {
	var stdout, stderr bytes.Buffer
	setup := &fakeDaemonSetup{uninstallResult: vmd.UninstallResult{
		UnitPath: "/home/user/.config/systemd/user/vm-daemon.service", Removed: true,
	}}
	command := newTestCLI(&stdout, &stderr)
	command.DaemonSetup = setup
	if code := command.Run(t.Context(), []string{"setup", "--uninstall"}); code != 0 {
		t.Fatalf("setup uninstall code = %d, stderr = %q", code, stderr.String())
	}
	if !setup.uninstallCalled || setup.called {
		t.Fatalf("setup calls = install %t, uninstall %t", setup.called, setup.uninstallCalled)
	}
	if stdout.String() != setup.uninstallResult.String() {
		t.Fatalf("uninstall output = %q, want %q", stdout.String(), setup.uninstallResult.String())
	}
}

type fakeDaemonServer struct {
	called      bool
	commandOnly bool
	err         error
}

func (f *fakeDaemonServer) Serve(context.Context) error {
	f.called = true
	return f.err
}

func (f *fakeDaemonServer) ServeCommands(context.Context) error {
	f.called = true
	f.commandOnly = true
	return f.err
}

func TestSetupCommandRegistersUserDaemon(t *testing.T) {
	var stdout, stderr bytes.Buffer
	setup := &fakeDaemonSetup{result: vmd.SetupResult{
		UnitPath:   "/home/user/.config/systemd/user/vm-daemon.service",
		Executable: "/usr/local/bin/vm", SocketPath: "/run/user/1000/vm/daemon.sock",
	}}
	command := newTestCLI(&stdout, &stderr)
	command.DaemonSetup = setup
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "setup"}); code != 0 {
		t.Fatalf("setup code = %d, stderr = %q", code, stderr.String())
	}
	if !setup.called {
		t.Fatal("daemon setup was not called")
	}
	if command.Store != nil {
		t.Fatalf("setup initialized unrelated state store %q", command.Store.Dir())
	}
	want := setup.result.String()
	if stdout.String() != want {
		t.Fatalf("setup output = %q, want %q", stdout.String(), want)
	}
}

func TestDaemonCommandRunsForegroundServer(t *testing.T) {
	var stdout, stderr bytes.Buffer
	server := &fakeDaemonServer{}
	command := newTestCLI(&stdout, &stderr)
	command.DaemonServer = server
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "daemon"}); code != 0 {
		t.Fatalf("daemon code = %d, stderr = %q", code, stderr.String())
	}
	if !server.called {
		t.Fatal("daemon server was not called")
	}
}

func TestDaemonCommandCanOmitHostPowerListener(t *testing.T) {
	var stdout, stderr bytes.Buffer
	server := &fakeDaemonServer{}
	command := newTestCLI(&stdout, &stderr)
	command.DaemonServer = server
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "daemon", "--command-only"}); code != 0 {
		t.Fatalf("daemon code = %d, stderr = %q", code, stderr.String())
	}
	if !server.called || !server.commandOnly {
		t.Fatalf("daemon calls = called %t, command-only %t", server.called, server.commandOnly)
	}
}

func TestDaemonCommandsRejectArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := newTestCLI(&stdout, &stderr)
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "setup", "extra"}); code != 2 {
		t.Fatalf("setup code = %d, want 2", code)
	}
	if got := stderr.String(); got != "vm: command does not accept these arguments\n  command: vm setup\n  unexpected arguments: extra\n  usage: vm setup [--uninstall]\n" {
		t.Fatalf("stderr = %q", got)
	}
}
