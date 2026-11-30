// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	toolloginctl "github.com/NVIDIA/vmctl/internal/clients/loginctl"
	toolsystemd "github.com/NVIDIA/vmctl/internal/clients/systemd"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const ServiceName = "vm-daemon.service"

const managedUnitMarker = "# Managed by vm setup.\n"

const serviceUnitHeader = "[Unit]\n" +
	"Description=vm user runtime daemon\n" +
	"After=default.target\n\n" +
	"[Service]\n"

const serviceUnitPrefix = serviceUnitHeader +
	"Type=notify\n" +
	"NotifyAccess=main\n" +
	"TimeoutStartSec=30s\n" +
	"ExecStart="

const legacyServiceUnitPrefix = serviceUnitHeader +
	"Type=simple\n" +
	"ExecStart="

const legacyServiceUnitSuffix = " daemon\n" +
	"Restart=on-failure\n" +
	"RestartSec=1s\n" +
	"UMask=0077\n" +
	"KillMode=process\n\n" +
	"[Install]\n" +
	"WantedBy=default.target\n"

const serviceUnitSuffix = " daemon\n" +
	"Restart=on-failure\n" +
	"RestartSec=1s\n" +
	"UMask=0077\n" +
	"StateDirectory=vm\n" +
	"StateDirectoryMode=0700\n" +
	"KillMode=process\n\n" +
	"[Install]\n" +
	"WantedBy=default.target\n"

type SetupResult struct {
	UnitPath      string
	SocketPath    string
	Executable    string
	Username      string
	LingerKnown   bool
	LingerEnabled bool
}

type UninstallResult struct {
	UnitPath string
	Removed  bool
	Username string
}

type SetupManager struct {
	Systemd       toolsystemd.Client
	Executable    func() (string, error)
	UserConfigDir func() (string, error)
	EffectiveUID  func() int
	CurrentUser   func() (*user.User, error)
	Loginctl      toolloginctl.Client
}

func NewSetupManager(systemd toolsystemd.Client) *SetupManager {
	return &SetupManager{Systemd: systemd, Executable: os.Executable, UserConfigDir: os.UserConfigDir, EffectiveUID: os.Geteuid, CurrentUser: user.Current, Loginctl: toolloginctl.NewLive()}
}

func (m *SetupManager) Install(ctx context.Context) (SetupResult, error) {
	if m.effectiveUID() == 0 {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "user daemon setup must not run as root", Hint: "run 'vm setup' without sudo from the user account that owns the VMs"}
	}
	username, err := m.username()
	if err != nil {
		return SetupResult{}, err
	}
	lingerKnown := false
	lingerEnabled := false
	if m.Loginctl != nil {
		lingerEnabled, err = m.Loginctl.LingerEnabled(ctx, username)
		if err != nil {
			return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "user lingering status cannot be inspected", Fields: []diagnostic.Field{{Label: "user", Value: username}}, Hint: "run 'loginctl show-user " + username + " -p Linger', then retry 'vm setup'", Cause: err}
		}
		lingerKnown = true
	}
	socketPath, err := RuntimeSocketPath()
	if err != nil {
		return SetupResult{}, err
	}
	executable := m.Executable
	if executable == nil {
		executable = os.Executable
	}
	path, err := executable()
	if err != nil {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable path cannot be determined", Hint: "run setup with the vm executable that the user service should own", Cause: err}
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable path cannot be resolved", Fields: []diagnostic.Field{{Label: "received path", Value: path}}, Cause: err}
	}
	info, err := os.Stat(path)
	if err != nil {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "vm executable cannot be inspected", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm executable is not runnable", Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "expected", Value: "an executable regular file"}}}
	}
	unitPath, err := m.unitPath()
	if err != nil {
		return SetupResult{}, err
	}
	unitDirectory := filepath.Dir(unitPath)
	if err := action.Do(ctx, "create user service directory", func() error {
		return os.MkdirAll(unitDirectory, 0o755) // #nosec G301 -- systemd user unit directories are intentionally owner-writable and publicly traversable
	}); err != nil {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "user service directory cannot be created", Fields: []diagnostic.Field{{Label: "expected path", Value: unitDirectory}}, Cause: err}
	}
	content, err := serviceUnit(path)
	if err != nil {
		return SetupResult{}, err
	}
	if err := action.Do(ctx, "publish vm daemon user service", func() error {
		return writeUnitAtomic(unitPath, []byte(content))
	}); err != nil {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon user service cannot be installed", Fields: []diagnostic.Field{{Label: "expected path", Value: unitPath}}, Cause: err}
	}
	if m.Systemd == nil {
		return SetupResult{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "user service manager is unavailable", Fields: []diagnostic.Field{{Label: "installed unit", Value: unitPath}}, Hint: "run 'systemctl --user daemon-reload' and enable vm-daemon.service"}
	}
	if err := m.Systemd.ReloadUser(ctx); err != nil {
		return SetupResult{}, systemdSetupError("reload the user service manager", unitPath, err)
	}
	if err := m.Systemd.EnableUser(ctx, ServiceName); err != nil {
		return SetupResult{}, systemdSetupError("enable the user daemon", unitPath, err)
	}
	if err := m.Systemd.RestartUser(ctx, ServiceName); err != nil {
		return SetupResult{}, systemdSetupError("start the current user daemon executable", unitPath, err)
	}
	return SetupResult{UnitPath: unitPath, SocketPath: socketPath, Executable: path, Username: username, LingerKnown: lingerKnown, LingerEnabled: lingerEnabled}, nil
}

func (m *SetupManager) Uninstall(ctx context.Context) (UninstallResult, error) {
	if m.effectiveUID() == 0 {
		return UninstallResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "user daemon uninstall must not run as root", Hint: "run 'vm setup --uninstall' without sudo from the user account that owns the VMs"}
	}
	username, err := m.username()
	if err != nil {
		return UninstallResult{}, err
	}
	unitPath, err := m.unitPath()
	if err != nil {
		return UninstallResult{}, err
	}
	info, err := os.Lstat(unitPath)
	if errors.Is(err, os.ErrNotExist) {
		return UninstallResult{UnitPath: unitPath, Username: username}, nil
	}
	if err != nil {
		return UninstallResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon user service cannot be inspected", Fields: []diagnostic.Field{{Label: "expected path", Value: unitPath}}, Cause: err}
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return UninstallResult{}, unmanagedUnitError(unitPath, "the path is not a regular file")
	}
	content, err := os.ReadFile(unitPath) // #nosec G304 -- unitPath is the validated systemd user unit destination
	if err != nil {
		return UninstallResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon user service cannot be read", Fields: []diagnostic.Field{{Label: "expected path", Value: unitPath}}, Cause: err}
	}
	if !isManagedUnit(content) {
		return UninstallResult{}, unmanagedUnitError(unitPath, "the unit does not match the vm-managed service contract")
	}
	if m.Systemd == nil {
		return UninstallResult{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "user service manager is unavailable", Fields: []diagnostic.Field{{Label: "managed unit", Value: unitPath}}, Hint: "disable vm-daemon.service manually before removing its unit file"}
	}
	if err := m.Systemd.DisableUserNow(ctx, ServiceName); err != nil {
		return UninstallResult{}, systemdUninstallError("disable and stop the user daemon", unitPath, err)
	}
	if err := action.Do(ctx, "remove vm daemon user service", func() error {
		return os.Remove(unitPath)
	}); err != nil {
		return UninstallResult{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon user service cannot be removed", Fields: []diagnostic.Field{{Label: "expected path", Value: unitPath}, {Label: "stage", Value: "remove the disabled unit file"}}, Hint: "repair the unit path permissions, then retry 'vm setup --uninstall'", Cause: err}
	}
	if err := action.Do(ctx, "sync user service removal", func() error {
		return syncParentDirectory(unitPath)
	}); err != nil {
		return UninstallResult{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon user service removal could not be synchronized", Fields: []diagnostic.Field{{Label: "removed path", Value: unitPath}}, Hint: "run 'systemctl --user daemon-reload' before retrying or reinstalling", Cause: err}
	}
	if err := m.Systemd.ReloadUser(ctx); err != nil {
		return UninstallResult{}, systemdUninstallError("reload the user service manager after removal", unitPath, err)
	}
	return UninstallResult{UnitPath: unitPath, Removed: true, Username: username}, nil
}

func (m *SetupManager) username() (string, error) {
	current := m.CurrentUser
	if current == nil {
		current = user.Current
	}
	account, err := current()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "current user cannot be identified", Cause: err}
	}
	if account.Username == "" {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "current user cannot be identified", Fields: []diagnostic.Field{{Label: "reason", Value: "account username is empty"}}}
	}
	return account.Username, nil
}

func (m *SetupManager) effectiveUID() int {
	if m.EffectiveUID != nil {
		return m.EffectiveUID()
	}
	return os.Geteuid()
}

func (m *SetupManager) unitPath() (string, error) {
	configDir := m.UserConfigDir
	if configDir == nil {
		configDir = os.UserConfigDir
	}
	base, err := configDir()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "user service directory cannot be determined", Cause: err}
	}
	if !filepath.IsAbs(base) {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "user service directory is unsafe", Fields: []diagnostic.Field{{Label: "received path", Value: base}, {Label: "expected", Value: "an absolute user configuration directory"}}}
	}
	return filepath.Join(base, "systemd", "user", ServiceName), nil
}

func serviceUnit(executable string) (string, error) {
	quoted, err := quoteSystemdArgument(executable)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm executable path cannot be represented in a user service", Fields: []diagnostic.Field{{Label: "received path", Value: executable}}, Cause: err}
	}
	return managedUnitMarker + serviceUnitPrefix + quoted + serviceUnitSuffix, nil
}

func isManagedUnit(content []byte) bool {
	unit := string(content)
	unit = strings.TrimPrefix(unit, managedUnitMarker)
	return isManagedUnitShape(unit, serviceUnitPrefix, serviceUnitSuffix) ||
		isManagedUnitShape(unit, serviceUnitPrefix, legacyServiceUnitSuffix) ||
		isManagedUnitShape(unit, legacyServiceUnitPrefix, legacyServiceUnitSuffix)
}

func isManagedUnitShape(unit, prefix, suffix string) bool {
	if !strings.HasPrefix(unit, prefix) || !strings.HasSuffix(unit, suffix) {
		return false
	}
	quoted := strings.TrimSuffix(strings.TrimPrefix(unit, prefix), suffix)
	if quoted == "" || strings.ContainsAny(quoted, "\r\n") {
		return false
	}
	executable, err := strconv.Unquote(quoted)
	return err == nil && filepath.IsAbs(executable)
}

func unmanagedUnitError(path, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "user service is not managed by vm setup",
		Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "reason", Value: reason}},
		Hint:   "inspect the unit and remove it manually only if it is safe to do so",
	}
}

func quoteSystemdArgument(value string) (string, error) {
	if value == "" || strings.IndexByte(value, 0) >= 0 || strings.ContainsAny(value, "\r\n") {
		return "", errors.New("argument is empty or contains a control character")
	}
	quoted := strconv.Quote(value)
	return strings.ReplaceAll(quoted, "%", "%%"), nil
}

func writeUnitAtomic(path string, content []byte) (returnErr error) {
	current, err := os.ReadFile(path) // #nosec G304 -- path is the validated systemd user unit destination
	if err == nil && bytes.Equal(current, content) {
		return os.Chmod(path, 0o644) // #nosec G302 -- systemd unit files are intentionally non-secret and publicly readable
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".vm-daemon-service-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() {
		if cleanupErr := os.Remove(temporaryPath); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = retainCleanup(returnErr, cleanupErr)
		}
	}()
	if err := temporary.Chmod(0o644); err != nil {
		return diagnostic.WithRelated(err, temporary.Close())
	}
	if _, err := temporary.Write(content); err != nil {
		return diagnostic.WithRelated(err, temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		return diagnostic.WithRelated(err, temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return syncParentDirectory(path)
}

func syncParentDirectory(path string) error {
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func systemdSetupError(stage, unitPath string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{
		Code: code, Summary: "vm daemon user service could not be activated",
		Fields: []diagnostic.Field{{Label: "installed unit", Value: unitPath}, {Label: "stage", Value: stage}},
		Hint:   "ensure the user service manager is running, then retry 'vm setup'", Cause: cause,
	}
}

func systemdUninstallError(stage, unitPath string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{
		Code: code, Summary: "vm daemon user service could not be uninstalled",
		Fields: []diagnostic.Field{{Label: "managed unit", Value: unitPath}, {Label: "stage", Value: stage}},
		Hint:   "inspect vm-daemon.service with systemctl --user, then retry 'vm setup --uninstall'", Cause: cause,
	}
}

func (r SetupResult) String() string {
	output := fmt.Sprintf("Installed user service: %s\nDaemon executable: %s\nDaemon socket: %s\nStarted user service: %s\n", r.UnitPath, r.Executable, r.SocketPath, ServiceName)
	if !r.LingerKnown {
		return output
	}
	if r.LingerEnabled {
		return output + fmt.Sprintf("User lingering: enabled (%s)\n", r.Username)
	}
	return output + fmt.Sprintf("User lingering: disabled (%s)\nVM and network runtimes plus BMC power control may stop when this user's service manager exits; the daemon will not start at boot.\nhint: enable lingering and verify it:\n    sudo loginctl enable-linger %s\n    loginctl show-user %s -p Linger\n  disable it later with:\n    sudo loginctl disable-linger %s\n", r.Username, r.Username, r.Username, r.Username)
}

func (r UninstallResult) String() string {
	if !r.Removed {
		return fmt.Sprintf("User service is not installed: %s\n", r.UnitPath)
	}
	output := fmt.Sprintf("Removed user service: %s\nStopped user service: %s\nUninstall did not request VM or network runtime teardown.\nUser lingering was not changed.\n", r.UnitPath, ServiceName)
	if r.Username != "" {
		output += fmt.Sprintf("Disable lingering explicitly if it is no longer needed: sudo loginctl disable-linger %s\n", r.Username)
	}
	return output + "Run 'vm setup' to register the daemon again.\n"
}
