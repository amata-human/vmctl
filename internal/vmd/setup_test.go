// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeSystemd struct {
	reloaded  bool
	reloads   int
	enabled   string
	restarted string
	disabled  string
	disables  int
}

type fakeLoginctl struct{ enabled bool }

func (f fakeLoginctl) LingerEnabled(context.Context, string) (bool, error) { return f.enabled, nil }

func (f *fakeSystemd) ReloadUser(context.Context) error {
	f.reloaded = true
	f.reloads++
	return nil
}

func (f *fakeSystemd) DisableUserNow(_ context.Context, unit string) error {
	f.disabled = unit
	f.disables++
	return nil
}

func (f *fakeSystemd) EnableUser(_ context.Context, unit string) error {
	f.enabled = unit
	return nil
}

func (f *fakeSystemd) RestartUser(_ context.Context, unit string) error {
	f.restarted = unit
	return nil
}

func TestSetupInstallsAndStartsUserUnit(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "vm build")
	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(root, "run")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	systemd := &fakeSystemd{}
	manager := &SetupManager{
		Systemd: systemd, Executable: func() (string, error) { return executable, nil },
		UserConfigDir: func() (string, error) { return filepath.Join(root, "config"), nil },
		EffectiveUID:  func() int { return 1000 },
		Loginctl:      fakeLoginctl{enabled: false},
	}
	result, err := manager.Install(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(result.UnitPath)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(content)
	for _, expected := range []string{
		managedUnitMarker,
		"Type=notify", "NotifyAccess=main", "TimeoutStartSec=30s",
		`ExecStart="` + executable + `" daemon`,
		"Restart=on-failure", "UMask=0077", "StateDirectory=vm", "StateDirectoryMode=0700",
		"KillMode=process", "WantedBy=default.target",
	} {
		if !strings.Contains(unit, expected) {
			t.Fatalf("unit missing %q:\n%s", expected, unit)
		}
	}
	if !systemd.reloaded || systemd.enabled != ServiceName || systemd.restarted != ServiceName {
		t.Fatalf("systemd calls = reload %t, enabled %q, restarted %q", systemd.reloaded, systemd.enabled, systemd.restarted)
	}
	if result.SocketPath != filepath.Join(runtimeDir, "vm", SocketName) {
		t.Fatalf("socket = %q", result.SocketPath)
	}
	wantOutput := "Installed user service: " + result.UnitPath + "\n" +
		"Daemon executable: " + result.Executable + "\n" +
		"Daemon socket: " + result.SocketPath + "\n" +
		"Started user service: vm-daemon.service\n" +
		"User lingering: disabled (" + result.Username + ")\n" +
		"VM and network runtimes plus BMC power control may stop when this user's service manager exits; the daemon will not start at boot.\n" +
		"hint: enable lingering and verify it:\n" +
		"    sudo loginctl enable-linger " + result.Username + "\n" +
		"    loginctl show-user " + result.Username + " -p Linger\n" +
		"  disable it later with:\n" +
		"    sudo loginctl disable-linger " + result.Username + "\n"
	if !result.LingerKnown || result.LingerEnabled || result.String() != wantOutput {
		t.Fatalf("linger setup result = %#v, output %q", result, result.String())
	}
}

func TestSetupUninstallStopsAndRemovesManagedUserUnit(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "vm")
	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(root, "run")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	systemd := &fakeSystemd{}
	manager := &SetupManager{
		Systemd: systemd, Executable: func() (string, error) { return executable, nil },
		UserConfigDir: func() (string, error) { return filepath.Join(root, "config"), nil },
		EffectiveUID:  func() int { return 1000 },
	}
	installed, err := manager.Install(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	result, err := manager.Uninstall(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Removed || result.UnitPath != installed.UnitPath {
		t.Fatalf("uninstall result = %#v", result)
	}
	if systemd.disabled != ServiceName || systemd.disables != 1 || systemd.reloads != 2 {
		t.Fatalf("systemd uninstall calls = disabled %q x%d, reloads %d", systemd.disabled, systemd.disables, systemd.reloads)
	}
	if _, err := os.Lstat(installed.UnitPath); !os.IsNotExist(err) {
		t.Fatalf("unit remains after uninstall: %v", err)
	}
	want := "Removed user service: " + installed.UnitPath + "\n" +
		"Stopped user service: vm-daemon.service\n" +
		"Uninstall did not request VM or network runtime teardown.\n" +
		"User lingering was not changed.\n" +
		"Disable lingering explicitly if it is no longer needed: sudo loginctl disable-linger " + installed.Username + "\n" +
		"Run 'vm setup' to register the daemon again.\n"
	if result.String() != want {
		t.Fatalf("uninstall output = %q, want %q", result.String(), want)
	}

	second, err := manager.Uninstall(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second.Removed || systemd.disables != 1 || systemd.reloads != 2 {
		t.Fatalf("idempotent uninstall = %#v, disables %d, reloads %d", second, systemd.disables, systemd.reloads)
	}
	if want := "User service is not installed: " + installed.UnitPath + "\n"; second.String() != want {
		t.Fatalf("second uninstall output = %q, want %q", second.String(), want)
	}
}

func TestSetupUninstallRefusesUnmanagedUnit(t *testing.T) {
	root := t.TempDir()
	unitDirectory := filepath.Join(root, "config", "systemd", "user")
	if err := os.MkdirAll(unitDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	unitPath := filepath.Join(unitDirectory, ServiceName)
	if err := os.WriteFile(unitPath, []byte("[Service]\nExecStart=/bin/false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	systemd := &fakeSystemd{}
	manager := &SetupManager{
		Systemd: systemd, UserConfigDir: func() (string, error) { return filepath.Join(root, "config"), nil },
		EffectiveUID: func() int { return 1000 },
	}
	_, err := manager.Uninstall(t.Context())
	if err == nil || !strings.Contains(err.Error(), "not managed by vm setup") {
		t.Fatalf("error = %v", err)
	}
	if systemd.disables != 0 || systemd.reloads != 0 {
		t.Fatalf("unmanaged unit changed systemd: disables %d, reloads %d", systemd.disables, systemd.reloads)
	}
	if _, err := os.Stat(unitPath); err != nil {
		t.Fatalf("unmanaged unit was removed: %v", err)
	}
}

func TestSetupUninstallRecognizesLegacyManagedUnit(t *testing.T) {
	unit, err := serviceUnit("/usr/local/bin/vm")
	if err != nil {
		t.Fatal(err)
	}
	markerless := strings.TrimPrefix(unit, managedUnitMarker)
	if !isManagedUnit([]byte(markerless)) {
		t.Fatal("markerless vm-managed unit was not recognized")
	}
	previous := strings.Replace(markerless, serviceUnitSuffix, legacyServiceUnitSuffix, 1)
	if !isManagedUnit([]byte(previous)) {
		t.Fatal("previous Type=notify vm-managed unit was not recognized")
	}
	legacy := strings.Replace(previous, serviceUnitPrefix, legacyServiceUnitPrefix, 1)
	if !isManagedUnit([]byte(legacy)) {
		t.Fatal("Type=simple vm-managed unit was not recognized")
	}
	if isManagedUnit([]byte(unit + "Environment=EXTRA=value\n")) {
		t.Fatal("customized vm-managed unit was accepted for removal")
	}
}

func TestSetupRefusesRootOwnedUserService(t *testing.T) {
	manager := &SetupManager{EffectiveUID: func() int { return 0 }}
	_, err := manager.Install(t.Context())
	if err == nil || !strings.Contains(err.Error(), "must not run as root") {
		t.Fatalf("error = %v", err)
	}
}

func TestSetupUninstallRefusesRoot(t *testing.T) {
	manager := &SetupManager{EffectiveUID: func() int { return 0 }}
	_, err := manager.Uninstall(t.Context())
	if err == nil || !strings.Contains(err.Error(), "uninstall must not run as root") {
		t.Fatalf("error = %v", err)
	}
}

func TestServiceUnitEscapesSystemdPercentSpecifier(t *testing.T) {
	unit, err := serviceUnit("/tmp/vm%build")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unit, `ExecStart="/tmp/vm%%build" daemon`) {
		t.Fatalf("unit = %q", unit)
	}
}
