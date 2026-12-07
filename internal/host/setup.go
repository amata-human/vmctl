// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	toolacl "github.com/NVIDIA/vmctl/internal/clients/acl"
	toolapparmor "github.com/NVIDIA/vmctl/internal/clients/apparmor"
	toolapt "github.com/NVIDIA/vmctl/internal/clients/apt"
	toolaptrepository "github.com/NVIDIA/vmctl/internal/clients/aptrepository"
	toolmodule "github.com/NVIDIA/vmctl/internal/clients/module"
	toolpasst "github.com/NVIDIA/vmctl/internal/clients/passt"
	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	toolrpm "github.com/NVIDIA/vmctl/internal/clients/rpm"
	tooludev "github.com/NVIDIA/vmctl/internal/clients/udev"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/gotoolchain"
	"github.com/NVIDIA/vmctl/internal/nativeqemu"
)

var RuntimePackages = []string{
	"qemu-system-x86", "qemu-system-arm", "qemu-efi-aarch64", "qemu-utils", "ipxe-qemu", "iproute2", "openssh-client",
	"acl", "util-linux", "wireguard-tools", "apparmor", "packer", "build-essential", "curl", "xz-utils",
	// swtpm backs stack VMs that declare tpm; swtpm-tools supplies swtpm_setup and swtpm-localca.
	"swtpm", "swtpm-tools",
	// The t64 package provides this runtime ABI name on supported 64-bit APT hosts.
	"libusbredirparser1",
}

var nativeQEMUPackages = []string{"build-essential", "bzip2", "meson", "ninja-build", "pkg-config", "python3-venv", "python3-tomli", "python3-pip", "python3-wheel", "python3-setuptools", "libglib2.0-dev", "libpixman-1-dev", "zlib1g-dev", "libfdt-dev", "libslirp-dev", "libusbredirparser-dev", "curl", "xz-utils", "patch"}

var BuildPackages = []string{"xorriso", "qemu-user-binfmt", "gcc-aarch64-linux-gnu"}

// deviceBuildPackages supply the C compiler that native device builds use.
var deviceBuildPackages = []string{"build-essential"}

const (
	appArmorABI4Path        = "/etc/apparmor.d/abi/4.0"
	appArmorRestrictionPath = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
	deviceACLRulePathFormat = "/etc/udev/rules.d/99-vm-device-acl-%d.rules"
	legacyACLRulePathFormat = "/etc/udev/rules.d/70-vm-uaccess-%d.rules"
	modulesLoadPath         = "/etc/modules-load.d/vmctl.conf"
)

type SetupOptions struct {
	Apply         bool
	Development   bool
	SkipDeps      bool
	BuildTools    bool
	NativeDevices bool
	// DeviceBuilds installs the managed Go toolchain and a C compiler for
	// 'vm devices build' and stack build declarations.
	DeviceBuilds bool
	AcceptAll    bool
	UserID       int
}

type SetupManager struct {
	QEMURuntimePath, QEMURuntimeBuildID string
	QEMUPrebuiltURL, QEMUPrebuiltSHA256 string
	NativeQEMUSourceSHA256              string
	NativeQEMUQMPSHA256                 string
	NativeQEMUSourceURL                 string
	NativeQEMUQMPWheelURL               string
	InstallNative                       func(context.Context) error
	InstallPasst                        func(context.Context) error
	InstallGo                           func(context.Context) error
	Stdout                              io.Writer
	Stderr                              io.Writer
	Stdin                               io.Reader
	Apt                                 toolapt.Client
	AptRepository                       toolaptrepository.Client
	DNF                                 toolrpm.Client
	YUM                                 toolrpm.Client
	AppArmor                            toolapparmor.Client
	Udev                                tooludev.Client
	Modules                             toolmodule.Client
	ACL                                 toolacl.Client
	GOOS                                string
	GOARCH                              string
	Root                                string
	Executable                          func() (string, error)
	EffectiveUID                        func() int
	RealUID                             func() int
	Getenv                              func(string) string
	Stat                                func(string) (os.FileInfo, error)
}

type aptDependencyOperation struct {
	action               string
	stage                string
	informationalSummary string
	startedHint          string
	retrySummary         string
	failureSummary       string
	failureHint          string
}

var (
	aptUpdateOperation = aptDependencyOperation{
		action:               "package metadata update",
		stage:                "update package metadata",
		informationalSummary: "package metadata was updated, but subprocess reporting failed",
		startedHint:          "rerun the same host-dependencies command to complete the package metadata update",
		retrySummary:         "package metadata update should be retried",
		failureSummary:       "host package metadata could not be updated",
		failureHint:          "check repository connectivity and retry",
	}
	aptInstallOperation = aptDependencyOperation{
		action:               "host dependency installation",
		stage:                "install required packages",
		informationalSummary: "host dependencies were installed, but subprocess reporting failed",
		startedHint:          "rerun the same host-dependencies command; if apt reports interrupted package configuration, follow its `dpkg --configure -a` recovery instruction",
		retrySummary:         "host dependency installation should be retried",
		failureSummary:       "host dependencies could not be installed",
		failureHint:          "resolve the package-manager failure and retry",
	}
)

func NewSetupManager(stdout, stderr io.Writer) *SetupManager {
	return &SetupManager{
		Stdout: stdout, Stderr: stderr,
		Stdin: os.Stdin,
		Apt:   toolapt.NewLive(stdout, stderr), AptRepository: toolaptrepository.NewLive(""),
		DNF: toolrpm.NewLive("dnf", stdout, stderr), YUM: toolrpm.NewLive("yum", stdout, stderr),
		AppArmor: toolapparmor.NewLive(stdout, stderr),
		Udev:     tooludev.NewLive(stdout, stderr), Modules: toolmodule.NewLive(stdout, stderr),
		ACL:  toolacl.NewLive(stdout, stderr),
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Executable: os.Executable,
		EffectiveUID: os.Geteuid, RealUID: os.Getuid, Getenv: os.Getenv,
		Stat: os.Stat,
	}
}

func (m *SetupManager) Dependencies(ctx context.Context, install, buildTools bool) error {
	return m.DependenciesWithNativeDevices(ctx, install, buildTools, false, false)
}

func (m *SetupManager) DependenciesWithNativeDevices(ctx context.Context, install, buildTools, nativeDevices, acceptAll bool) error {
	return m.dependencies(ctx, install, buildTools, nativeDevices || m.QEMURuntimePath != "" || m.QEMUPrebuiltURL != "", acceptAll)
}
func (m *SetupManager) dependencies(ctx context.Context, install, buildTools, nativeDevices, acceptAll bool) error {
	if err := m.validatePlatform(); err != nil {
		return err
	}
	manager, err := m.packageManager()
	if err != nil {
		return err
	}
	packages := manager.runtimePackages()
	if err := m.write("Package manager: %s\nRequired packages: %s\n", manager.name, strings.Join(packages, " ")); err != nil {
		return err
	}
	if err := m.write("Required package repository: %s (%s)\n", manager.repositoryName(), manager.repository()); err != nil {
		return err
	}
	if err := m.write("Passt: pinned source release %s (reuse an installed executable when present)\n", toolpasst.Version); err != nil {
		return err
	}
	if buildTools {
		packages = append(packages, manager.buildPackages()...)
		if err := m.write("Image-build packages: %s\n", strings.Join(manager.buildPackages(), " ")); err != nil {
			return err
		}
	}
	if nativeDevices {
		nativePackages := []string(nil)
		if m.QEMURuntimePath == "" && m.QEMUPrebuiltURL == "" {
			nativePackages = manager.nativePackages()
		}
		packages = append(packages, nativePackages...)
		if err := m.write("Native QEMU: %s (build %s)\n", m.target(nativeqemu.Root), (native.Builder{SourceSHA256: m.NativeQEMUSourceSHA256, QMPSHA256: m.NativeQEMUQMPSHA256}).BuildID()); err != nil {
			return err
		}
		if err := m.write("Native QEMU build dependencies: %s\n", strings.Join(nativePackages, " ")); err != nil {
			return err
		}
	}
	if !install {
		command := "sudo vm host deps --install"
		if buildTools {
			command += " --build-tools"
		}
		if nativeDevices {
			command += " --native-devices"
		}
		return m.write("No changes made. Run `%s` to install required packages.\n", command)
	}
	if m.effectiveUID() != 0 {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "host dependency installation requires root", Hint: "retry with 'sudo vm host deps --install'"}
	}
	if nativeDevices && manager.rpm != nil {
		if err := m.confirmCRB(ctx, manager.rpm, acceptAll); err != nil {
			return err
		}
	}
	if err := manager.configureRepository(ctx, m); err != nil {
		return err
	}
	if err := manager.update(ctx, m); err != nil {
		return err
	}
	if err := manager.install(ctx, m, packages); err != nil {
		return err
	}
	installPasst := m.InstallPasst
	if installPasst == nil {
		installer := toolpasst.Installer{Root: m.Root, Stdout: m.Stdout, Stderr: m.Stderr}
		installPasst = installer.Install
	}
	if err := action.Do(ctx, "install passt source release", func() error { return installPasst(ctx) }); err != nil {
		return err
	}
	if nativeDevices {
		install := m.InstallNative
		if install == nil {
			install = m.installQEMU
		}
		if err := action.Do(ctx, "install native QEMU frontend", func() error { return install(ctx) }); err != nil {
			return err
		}
	}
	return m.write("Required host dependencies installed.\n")
}

func (m *SetupManager) packerRepository() (toolaptrepository.Repository, error) {
	const osReleasePath = "/etc/os-release"
	data, err := os.ReadFile(m.target(osReleasePath))
	if err != nil {
		return toolaptrepository.Repository{}, hostPathError("host release metadata could not be read", osReleasePath, err)
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		values[strings.TrimSpace(key)] = value
	}
	suite := values["UBUNTU_CODENAME"]
	if suite == "" {
		suite = values["VERSION_CODENAME"]
	}
	repository := toolaptrepository.Repository{
		Name: "hashicorp", KeyURL: "https://apt.releases.hashicorp.com/gpg",
		KeyPath: "/etc/apt/keyrings/hashicorp.asc", SourcePath: "/etc/apt/sources.list.d/hashicorp.sources",
		ObsoleteSourcePaths: []string{"/etc/apt/sources.list.d/hashicorp.list"},
		URI:                 "https://apt.releases.hashicorp.com", Suite: suite, Component: "main", Architecture: hostSetupArchitecture,
	}
	if err := repository.Validate(); err != nil {
		return toolaptrepository.Repository{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "host release metadata is unsupported",
			Fields: []diagnostic.Field{{Label: "expected path", Value: osReleasePath}, {Label: "expected field", Value: "UBUNTU_CODENAME or VERSION_CODENAME"}},
			Hint:   "use a supported Debian or Ubuntu release", Cause: err,
		}
	}
	return repository, nil
}

func (m *SetupManager) configurePackerRepository(ctx context.Context, repository toolaptrepository.Repository) error {
	err := m.aptRepository().Configure(ctx, repository)
	if err == nil {
		return nil
	}
	fields := []diagnostic.Field{{Label: "repository", Value: repository.Name}, {Label: "repository URI", Value: repository.URI}}
	result := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "required package repository could not be configured", Fields: fields, Cause: err}
	switch {
	case diagnostic.IsPrimary(err, toolaptrepository.ErrContextCanceled):
		result.Summary = "required package repository configuration was canceled"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Code = diagnostic.CodeTimeout
			result.Summary = "required package repository configuration timed out"
		}
		result.Hint = "retry the same host setup command"
	case diagnostic.IsPrimary(err, toolaptrepository.ErrNetworkUnavailable):
		result.Summary = "required package repository could not be reached"
		result.Hint = "check network connectivity, DNS, and proxy configuration, then retry"
	case diagnostic.IsPrimary(err, toolaptrepository.ErrPermissionDenied):
		result.Code = diagnostic.CodePermission
		result.Summary = "required package repository configuration was denied"
		result.Hint = "run host setup as host root outside a restricted container or user namespace"
	case diagnostic.IsPrimary(err, toolaptrepository.ErrResourceExhausted):
		result.Summary = "the host is temporarily out of resources"
	case diagnostic.IsPrimary(err, toolaptrepository.ErrLocalResource):
		result.Summary = "a local host resource failed"
	case diagnostic.IsPrimary(err, toolaptrepository.ErrInvalidSigningKey):
		result.Summary = "required package repository returned an invalid signing key"
		result.Hint = "check the repository status and retry"
	case diagnostic.IsPrimary(err, toolaptrepository.ErrInvalidConfiguration):
		result.Code = diagnostic.CodeInternal
		result.Summary = "this is a VM bug"
		result.Fields = append(fields, diagnostic.Field{Label: "stage", Value: "configure required package repository"})
		result.Hint = "send this error to the VM developers"
	}
	return result
}

func (m *SetupManager) handleAptDependencyError(err error, operation aptDependencyOperation) error {
	if err == nil {
		return nil
	}
	if diagnostic.IsPrimary(err, toolapt.ErrInformational) {
		m.warn(operation.informationalSummary, err)
		return nil
	}

	fields := []diagnostic.Field{{Label: "package manager", Value: "apt-get"}, {Label: "stage", Value: operation.stage}}
	detailedFields := append([]diagnostic.Field(nil), fields...)
	var aptErr *toolapt.Error
	if errors.As(err, &aptErr) && aptErr.Reason != "" {
		detailedFields = append(detailedFields, diagnostic.Field{Label: "reason", Value: aptErr.Reason})
	}

	result := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Fields: fields, Cause: err}
	switch {
	case diagnostic.IsPrimary(err, toolapt.ErrContextCanceled):
		timing := "before it started"
		result.Summary = operation.action + " was canceled " + timing
		result.Hint = "try the same host-dependencies command again"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Code = diagnostic.CodeTimeout
			result.Summary = operation.action + " timed out " + timing
		}
		if aptErr != nil && aptErr.Started {
			timing = "after it started"
			result.Hint = operation.startedHint
			if result.Code == diagnostic.CodeTimeout {
				result.Summary = operation.action + " timed out " + timing
			} else {
				result.Summary = operation.action + " was canceled " + timing
			}
		}
	case diagnostic.IsPrimary(err, toolapt.ErrResourceExhausted):
		result.Summary = "the host is temporarily out of resources"
	case diagnostic.IsPrimary(err, toolapt.ErrLocalResource):
		result.Summary = "a local host resource failed"
		if errors.Is(err, toolapt.ErrRetry) {
			result.Fields = detailedFields
			result.Hint = "retry the same host-dependencies command after the reported condition clears"
		}
	case diagnostic.IsPrimary(err, toolapt.ErrPermissionDenied):
		result.Code = diagnostic.CodePermission
		result.Summary = operation.action + " was denied"
		result.Fields = detailedFields
		result.Hint = "run host setup as host root outside a restricted container or user namespace"
	case diagnostic.IsPrimary(err, toolapt.ErrNetworkUnavailable):
		result.Summary = "package repositories could not be reached"
		result.Fields = detailedFields
		result.Hint = "check network connectivity, DNS, and proxy configuration, then retry"
	case diagnostic.IsPrimary(err, toolapt.ErrRetry):
		result.Summary = operation.retrySummary
		result.Fields = detailedFields
		result.Hint = "retry the same host-dependencies command after the reported condition clears"
	case diagnostic.IsPrimary(err, toolapt.ErrPackageStateRecoveryRequired):
		result.Summary = "package-manager recovery is required"
		result.Fields = detailedFields
		result.Hint = "run `sudo dpkg --configure -a`, then retry the same host-dependencies command"
	case diagnostic.IsPrimary(err, toolapt.ErrRepositoryConfiguration):
		result.Summary = "apt repository configuration is invalid"
		result.Fields = detailedFields
		result.Hint = "repair apt sources and signing keys, then retry the same host-dependencies command"
	case diagnostic.IsPrimary(err, toolapt.ErrOperationNotSupported):
		result.Summary = "this host OS isn't supported"
		result.Fields = detailedFields
		result.CauseSensitive = true
	case diagnostic.IsPrimary(err, toolapt.ErrDependencyResolution):
		result.Summary = "package dependencies are broken"
		result.Fields = detailedFields
		result.Hint = "run `sudo apt-get --fix-broken install`, then retry the same host-dependencies command"
	case diagnostic.IsPrimary(err, toolapt.ErrExternalToolFailure):
		result.Summary = "apt-get failed"
	case diagnostic.IsPrimary(err, toolapt.ErrFailure):
		result.Code = diagnostic.CodeInternal
		result.Summary = "this is a VM bug"
		result.Hint = debugLogHint(err)
	default:
		result.Summary = operation.failureSummary
		result.Hint = operation.failureHint
	}
	return result
}

func (m *SetupManager) Setup(ctx context.Context, options SetupOptions) error {
	validate := m.validatePlatform
	if options.SkipDeps {
		validate = m.validateHostPlatform
	}
	if err := validate(); err != nil {
		return err
	}
	var packageManager hostPackageManager
	if !options.SkipDeps {
		var err error
		packageManager, err = m.packageManager()
		if err != nil {
			return err
		}
	}
	executable, err := m.executable()
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "current vm executable could not be located", Fields: []diagnostic.Field{{Label: "stage", Value: "locate executable"}}, Cause: err}
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "current vm executable path could not be resolved", Fields: []diagnostic.Field{{Label: "stage", Value: "resolve executable path"}}, Cause: err}
	}
	uid, err := m.invokingUID(options.UserID)
	if err != nil {
		return err
	}
	mode := "production"
	attachment := "/usr/local/bin/vm"
	profileName := "usr.local.bin.vm"
	if options.Development {
		mode, attachment, profileName = "development", executable, "vm-dev"
	}
	profilePath := filepath.Join("/etc/apparmor.d", profileName)
	if err := m.write("Mode: %s\nExecutable attachment: %s\nDevice ACL user: %d\n", mode, attachment, uid); err != nil {
		return err
	}
	if options.Apply && m.QEMURuntimePath == "" && m.QEMUPrebuiltURL == "" && !options.SkipDeps && packageManager.rpm != nil {
		if err := m.confirmCRB(ctx, packageManager.rpm, options.AcceptAll); err != nil {
			return err
		}
	}
	if !options.SkipDeps {
		if err := m.write("Package manager: %s\n", packageManager.name); err != nil {
			return err
		}
		if err := m.write("Dependencies: %s\n", strings.Join(packageManager.runtimePackages(), " ")); err != nil {
			return err
		}
		if err := m.write("Passt: pinned source release %s (reuse an installed executable when present)\n", toolpasst.Version); err != nil {
			return err
		}
		if err := m.write("Required package repository: %s (%s)\n", packageManager.repositoryName(), packageManager.repository()); err != nil {
			return err
		}
		if options.BuildTools {
			if err := m.write("Image-build packages: %s\n", strings.Join(packageManager.buildPackages(), " ")); err != nil {
				return err
			}
		}
	}
	{
		if err := m.write("Native QEMU: %s (build %s)\n", nativeqemu.Root, (native.Builder{SourceSHA256: m.NativeQEMUSourceSHA256, QMPSHA256: m.NativeQEMUQMPSHA256}).BuildID()); err != nil {
			return err
		}
		if !options.SkipDeps && m.QEMURuntimePath == "" && m.QEMUPrebuiltURL == "" {
			if err := m.write("Native QEMU build dependencies: %s\n", strings.Join(packageManager.nativePackages(), " ")); err != nil {
				return err
			}
		}
	}
	if options.DeviceBuilds {
		if err := m.write("Device build Go toolchain: %s (Go %s)\n", gotoolchain.Root, gotoolchain.Version); err != nil {
			return err
		}
		if !options.SkipDeps {
			if err := m.write("Device build dependencies: %s\n", strings.Join(packageManager.deviceBuildPackages(), " ")); err != nil {
				return err
			}
		}
	}
	if !options.Apply {
		appArmorABI4Available, err := m.appArmorABI4Available()
		if err != nil {
			return err
		}
		if err := m.writeSetupPolicies(profilePath, appArmorABI4Available, uid); err != nil {
			return err
		}
		command := "sudo vm host setup --apply"
		if options.NativeDevices {
			command += " --native-devices"
		}
		if options.DeviceBuilds {
			command += " --device-builds"
		}
		if options.BuildTools {
			command += " --build-tools"
		}
		return m.write("No changes made. Re-run with `%s` after reviewing this plan.\n", command)
	}
	if m.effectiveUID() != 0 {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "host setup requires root", Hint: "retry with 'sudo vm host setup --apply'"}
	}
	if !options.SkipDeps {
		if err := m.dependencies(ctx, true, options.BuildTools, false, options.AcceptAll); err != nil {
			return err
		}
	}
	{
		if !options.SkipDeps && m.QEMURuntimePath == "" && m.QEMUPrebuiltURL == "" {
			if err := packageManager.install(ctx, m, packageManager.nativePackages()); err != nil {
				return err
			}
		}
		install := m.InstallNative
		if install == nil {
			install = m.installQEMU
		}
		if err := action.Do(ctx, "install native QEMU frontend", func() error { return install(ctx) }); err != nil {
			return err
		}
	}
	if options.DeviceBuilds {
		if !options.SkipDeps {
			if err := packageManager.install(ctx, m, packageManager.deviceBuildPackages()); err != nil {
				return err
			}
		}
		install := m.InstallGo
		if install == nil {
			install = gotoolchain.Installer{Root: m.target(gotoolchain.Root)}.Install
		}
		if err := action.Do(ctx, "install Go toolchain", func() error { return install(ctx) }); err != nil {
			return err
		}
	}
	appArmorABI4Available, err := m.appArmorABI4Available()
	if err != nil {
		return err
	}
	if err := m.writeSetupPolicies(profilePath, appArmorABI4Available, uid); err != nil {
		return err
	}
	if !options.Development {
		data, err := os.ReadFile(executable) // #nosec G304 -- executable is this process's resolved path and is copied only after regular-file validation
		if err != nil {
			return hostPathError("current vm executable cannot be read", executable, err)
		}
		if err := m.installFile(ctx, "install vm executable", "/usr/local/bin/vm", data, 0o755); err != nil {
			return hostPathError("vm executable could not be installed", "/usr/local/bin/vm", err)
		}
	}
	if !appArmorABI4Available {
		if err := m.removeFile(ctx, "remove obsolete AppArmor profile", profilePath); err != nil {
			return hostPathError("obsolete AppArmor profile could not be removed", profilePath, err)
		}
	} else {
		profile := appArmorProfile(profileName, attachment)
		if err := m.installFile(ctx, "install AppArmor profile", profilePath, []byte(profile), 0o644); err != nil {
			return hostPathError("AppArmor profile could not be installed", profilePath, err)
		}
		appArmor := m.appArmor()
		appArmorAvailable, err := appArmor.Available()
		if err != nil {
			if diagnostic.IsPrimary(err, toolapparmor.ErrExecutableNotFound) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile loader is unavailable", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apparmor_parser"}}, Hint: "install the apparmor package, which provides apparmor_parser, and retry", Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrInvalidInstallation) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile loader installation is invalid", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apparmor_parser"}}, Hint: "reinstall the apparmor package, which provides apparmor_parser, and retry", Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrResourceExhausted) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "the host is temporarily out of resources", Fields: []diagnostic.Field{{Label: "stage", Value: "locate apparmor_parser"}}, Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrLocalResource) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "a local host resource failed", Fields: []diagnostic.Field{{Label: "stage", Value: "locate apparmor_parser"}}, Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrFailure) {
				return &diagnostic.Error{
					Code: diagnostic.CodeInternal, Summary: "this is a VM bug",
					Fields: []diagnostic.Field{{Label: "stage", Value: "locate apparmor_parser"}, {Label: "system error", Value: err.Error()}},
					Hint:   "send this error and debug output to the VM developers", Cause: err, CauseSensitive: true,
				}
			}
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile loader availability could not be checked", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apparmor_parser"}}, Cause: err}
		}
		if !appArmorAvailable {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile loader is unavailable", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apparmor_parser"}}, Hint: "install AppArmor tools and retry"}
		}
		err = appArmor.Reload(ctx, m.target(profilePath))
		if diagnostic.IsPrimary(err, toolapparmor.ErrInformational) {
			m.warn("AppArmor profile was loaded, but subprocess reporting failed", err)
			err = nil
		}
		if err != nil {
			if diagnostic.IsPrimary(err, toolapparmor.ErrInvalidInstallation) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile loader installation is invalid", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apparmor_parser"}, {Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Hint: "reinstall the apparmor package, which provides apparmor_parser, and retry", Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrContextCanceled) {
				code := diagnostic.CodeUnavailable
				summary := "AppArmor profile reload was canceled before it started"
				hint := "try the same host setup command again"
				var appArmorErr *toolapparmor.Error
				started := errors.As(err, &appArmorErr) && appArmorErr.Started
				if errors.Is(err, context.DeadlineExceeded) {
					code = diagnostic.CodeTimeout
					summary = "AppArmor profile reload timed out before it started"
				}
				if started {
					hint = "rerun the same host setup command to complete the AppArmor changes"
					if code == diagnostic.CodeTimeout {
						summary = "AppArmor profile reload timed out after it started"
					} else {
						summary = "AppArmor profile reload was canceled after it started"
					}
				}
				return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Hint: hint, Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrResourceExhausted) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "the host is temporarily out of resources", Fields: []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrPermissionDenied) {
				return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "AppArmor profile could not be loaded", Fields: []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Hint: "run host setup as host root outside a restricted container or user namespace", Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrOperationNotSupported) {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "this host OS isn't supported", Fields: []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrLocalResource) {
				fields := []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}
				hint := ""
				if errors.Is(err, toolapparmor.ErrRetry) {
					var appArmorErr *toolapparmor.Error
					if errors.As(err, &appArmorErr) && appArmorErr.Reason != "" {
						fields = append(fields, diagnostic.Field{Label: "reason", Value: appArmorErr.Reason})
					}
					hint = "retry the same host setup command"
				}
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "a local host resource failed", Fields: fields, Hint: hint, Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrRetry) {
				fields := []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}
				var appArmorErr *toolapparmor.Error
				if errors.As(err, &appArmorErr) && appArmorErr.Reason != "" {
					fields = append(fields, diagnostic.Field{Label: "reason", Value: appArmorErr.Reason})
				}
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile reload was interrupted", Fields: fields, Hint: "retry the same host setup command", Cause: err}
			}
			if diagnostic.IsPrimary(err, toolapparmor.ErrFailure) {
				return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "this is a VM bug", Fields: []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Hint: debugLogHint(err), Cause: err}
			}
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "AppArmor profile could not be loaded", Fields: []diagnostic.Field{{Label: "profile", Value: profileName}, {Label: "stage", Value: "reload AppArmor policy"}}, Hint: "inspect the AppArmor policy and retry", Cause: err}
		}
	}
	if err := m.ensurePasstPolicy(ctx); err != nil {
		return err
	}
	if err := m.ensureSwtpmPolicy(ctx); err != nil {
		return err
	}
	rule := strings.ReplaceAll(udevRule, "@VM_UID@", strconv.Itoa(uid))
	rulePath := fmt.Sprintf(deviceACLRulePathFormat, uid)
	if err := m.installFile(ctx, "install udev device ACL rule", rulePath, []byte(rule), 0o644); err != nil {
		return hostPathError("device ACL rule could not be installed", rulePath, err)
	}
	legacyRulePath := fmt.Sprintf(legacyACLRulePathFormat, uid)
	if err := m.removeFile(ctx, "remove obsolete udev device ACL rule", legacyRulePath); err != nil {
		return hostPathError("obsolete device ACL rule could not be removed", legacyRulePath, err)
	}
	// Loading the module only for this boot leaves a static device without the
	// user's ACL after reboot. Load it at boot so udev applies the rule again.
	if err := m.installFile(ctx, "install boot module configuration", modulesLoadPath, []byte("# Managed by vm host setup.\nvhost_vsock\n"), 0o644); err != nil {
		return hostPathError("boot module configuration could not be installed", modulesLoadPath, err)
	}
	udev := m.udev()
	if err := udev.ReloadRules(ctx); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "udev rules could not be reloaded", Fields: []diagnostic.Field{{Label: "stage", Value: "reload device rules"}}, Hint: "inspect udev and retry", Cause: err}
	}
	modules := m.modules()
	modulesAvailable, err := modules.Available()
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "kernel module loader availability could not be checked", Fields: []diagnostic.Field{{Label: "expected executable", Value: "modprobe"}}, Cause: err}
	}
	if modulesAvailable {
		if err := modules.Load(ctx, "vhost_vsock"); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "required kernel module could not be loaded", Fields: []diagnostic.Field{{Label: "module", Value: "vhost_vsock"}}, Hint: "inspect kernel module availability and retry", Cause: err}
		}
	}
	if err := udev.Settle(ctx); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "udev device events did not settle", Fields: []diagnostic.Field{{Label: "stage", Value: "wait for device rules"}}, Hint: "inspect udev and retry host setup", Cause: err}
	}
	var devices []string
	for _, path := range []string{"/dev/kvm", "/dev/vhost-vsock"} {
		if _, err := m.stat(m.target(path)); err == nil {
			devices = append(devices, m.target(path))
		} else if !errors.Is(err, os.ErrNotExist) {
			return hostPathError("VM device could not be inspected", path, err)
		}
	}
	if len(devices) != 0 {
		if err := m.acl().GrantReadWrite(ctx, uid, devices); err != nil {
			if diagnostic.IsPrimary(err, toolacl.ErrInformational) {
				m.warn("device ACLs were applied, but subprocess reporting failed", err)
			} else {
				code := diagnostic.CodePermission
				summary := "VM device access could not be granted"
				fields := []diagnostic.Field{{Label: "user ID", Value: strconv.Itoa(uid)}, {Label: "stage", Value: "apply device ACLs"}}
				hint := "inspect device ownership and ACL support before retrying"
				var aclErr *toolacl.Error
				errors.As(err, &aclErr)
				if errors.Is(err, toolacl.ErrRetry) {
					if aclErr != nil && aclErr.Reason != "" {
						fields = append(fields, diagnostic.Field{Label: "reason", Value: aclErr.Reason})
					}
				}
				switch {
				case diagnostic.IsPrimary(err, toolacl.ErrExecutableNotFound):
					code = diagnostic.CodeUnavailable
					if aclErr != nil && aclErr.Operation == toolacl.OperationVerifyReadWrite {
						hint = "install the acl package, which provides getfacl, and retry"
					} else {
						hint = "install the acl package, which provides setfacl, and retry"
					}
				case diagnostic.IsPrimary(err, toolacl.ErrInvalidInstallation):
					code = diagnostic.CodeUnavailable
					if aclErr != nil && aclErr.Operation == toolacl.OperationVerifyReadWrite {
						hint = "reinstall the acl package, which provides getfacl, and retry"
					} else {
						hint = "reinstall the acl package, which provides setfacl, and retry"
					}
				case diagnostic.IsPrimary(err, toolacl.ErrContextCanceled):
					code = diagnostic.CodeUnavailable
					summary = "device ACL application was canceled before it started"
					hint = "try the same host setup command again"
					var aclErr *toolacl.Error
					if errors.As(err, &aclErr) && aclErr.Started {
						summary = "device ACL application was canceled after it started"
						hint = "rerun the same host setup command to complete the ACL changes"
					}
					if errors.Is(err, context.DeadlineExceeded) {
						code = diagnostic.CodeTimeout
						if aclErr != nil && aclErr.Started {
							summary = "device ACL application timed out after it started"
						} else {
							summary = "device ACL application timed out before it started"
						}
					}
				case diagnostic.IsPrimary(err, toolacl.ErrResourceExhausted):
					code = diagnostic.CodeUnavailable
					summary = "the host is temporarily out of resources"
					hint = ""
				case diagnostic.IsPrimary(err, toolacl.ErrPermissionDenied):
					hint = "run host setup as host root outside a restricted container or user namespace"
				case diagnostic.IsPrimary(err, toolacl.ErrOperationNotSupported):
					code = diagnostic.CodeUnavailable
					summary = "this host OS isn't supported"
					hint = ""
				case diagnostic.IsPrimary(err, toolacl.ErrVerificationFailed):
					code = diagnostic.CodeUnavailable
					summary = "VM device access could not be verified"
					fields[1].Value = "verify device ACLs"
					hint = "inspect udev device rules and ACL support before retrying"
				case diagnostic.IsPrimary(err, toolacl.ErrLocalResource):
					code = diagnostic.CodeUnavailable
					summary = "a local host resource failed"
					hint = ""
					if errors.Is(err, toolacl.ErrRetry) {
						hint = "retry the same host setup command"
					}
				case diagnostic.IsPrimary(err, toolacl.ErrRetry):
					code = diagnostic.CodeUnavailable
					summary = "device ACL application was interrupted"
					hint = "retry the same host setup command"
				case diagnostic.IsPrimary(err, toolacl.ErrFailure):
					code = diagnostic.CodeInternal
					summary = "this is a VM bug"
					hint = debugLogHint(err)
				}
				return &diagnostic.Error{Code: code, Summary: summary, Fields: fields, Hint: hint, Cause: err}
			}
		}
	}
	return m.write("Host setup complete. Run `vm doctor` as the invoking user to verify readiness.\n")
}

func (m *SetupManager) confirmCRB(ctx context.Context, client toolrpm.Client, acceptAll bool) error {
	repositories, ok := client.(toolrpm.RepositoryClient)
	if !ok {
		return nil
	}
	present, enabled, err := repositories.CRBStatus(ctx)
	if err != nil {
		return handleRPMDependencyError("dnf", "inspect CRB repository", err)
	}
	if !present || enabled {
		return nil
	}
	if err := m.write("Rocky Linux's CRB repository is disabled.\nEnabling it changes the host's DNF repository configuration and allows future package installs and updates to use packages from CRB.\n"); err != nil {
		return err
	}
	if !acceptAll {
		if err := m.write("Enable CRB now? [y/N] "); err != nil {
			return err
		}
		input := m.Stdin
		if input == nil {
			input = os.Stdin
		}
		answer, readErr := bufio.NewReader(input).ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "CRB confirmation could not be read", Fields: []diagnostic.Field{{Label: "stream", Value: "standard input"}}, Cause: readErr}
		}
		if !strings.EqualFold(strings.TrimSpace(answer), "y") && !strings.EqualFold(strings.TrimSpace(answer), "yes") {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "CRB repository enablement was declined", Hint: "enable CRB manually or rerun with '--accept-all' to continue"}
		}
	}
	if err := client.Install(ctx, []string{"dnf-plugins-core"}); err != nil {
		return handleRPMDependencyError("dnf", "install repository management tools", err)
	}
	if err := repositories.EnableCRB(ctx); err != nil {
		return handleRPMDependencyError("dnf", "enable CRB repository", err)
	}
	return m.write("CRB repository enabled.\n")
}

func (m *SetupManager) validatePlatform() error {
	if err := m.validateHostPlatform(); err != nil {
		return err
	}
	_, err := m.packageManager()
	return err
}

func (m *SetupManager) validateHostPlatform() error {
	if m.GOOS != "linux" {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "automatic host setup is not supported on this operating system", Fields: []diagnostic.Field{{Label: "expected operating system", Value: "linux"}, {Label: "observed operating system", Value: m.GOOS}}}
	}
	if !hostSetupSupported || m.GOARCH != hostSetupArchitecture {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "automatic host setup is not supported on this architecture", Fields: []diagnostic.Field{{Label: "expected architecture", Value: "amd64 or arm64"}, {Label: "observed architecture", Value: m.GOARCH}}}
	}
	return nil
}

func (m *SetupManager) invokingUID(explicit int) (int, error) {
	if explicit < 0 {
		return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device ACL user ID is invalid", Fields: []diagnostic.Field{{Label: "received user ID", Value: strconv.Itoa(explicit)}, {Label: "expected", Value: "zero or a positive user ID"}}}
	}
	if explicit > 0 {
		return explicit, nil
	}
	if m.effectiveUID() != 0 {
		uid := m.realUID()
		if uid > 0 {
			return uid, nil
		}
	}
	value := m.getenv("SUDO_UID")
	uid, err := strconv.Atoi(value)
	if err != nil || uid <= 0 {
		return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "invoking user could not be identified", Fields: []diagnostic.Field{{Label: "expected", Value: "a positive --user-id or SUDO_UID"}}, Hint: "run through sudo or pass '--user-id UID'"}
	}
	return uid, nil
}

func (m *SetupManager) write(format string, values ...any) error {
	if _, err := fmt.Fprintf(m.Stdout, format, values...); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host setup output could not be written", Fields: []diagnostic.Field{{Label: "stream", Value: "standard output"}}, Cause: err}
	}
	return nil
}

func (m *SetupManager) writeSetupPolicies(profilePath string, appArmorABI4Available bool, uid int) error {
	if err := m.write("TPM AppArmor local policy: %s (when the packaged swtpm profile exists)\n", swtpmLocalPolicyPath); err != nil {
		return err
	}
	if appArmorABI4Available {
		if err := m.write("AppArmor profile: %s\n", profilePath); err != nil {
			return err
		}
	} else {
		if err := m.write("AppArmor profile: not required (ABI 4.0 unavailable)\n"); err != nil {
			return err
		}
	}
	if err := m.write("Device rule: "+deviceACLRulePathFormat+"\n", uid); err != nil {
		return err
	}
	return m.write("Boot module configuration: %s (vhost_vsock)\n", modulesLoadPath)
}

func (m *SetupManager) warn(summary string, err error) {
	detail := strings.ReplaceAll(err.Error(), "\n", "\n  ")
	if m.Stderr != nil {
		if _, writeErr := fmt.Fprintf(m.Stderr, "warning: %s\n  %s\n", summary, detail); writeErr == nil {
			return
		} else {
			log.Printf("host setup warning could not be written: %v", writeErr)
		}
	}
	log.Printf("warning: %s: %s", summary, detail)
}

func debugLogHint(err error) string {
	var artifact interface{ DebugLogPath() string }
	if errors.As(err, &artifact) && artifact.DebugLogPath() != "" {
		return "send the attached debug log to the VM developers"
	}
	return "set VM_SUBCOMMAND_DEBUG_DIR to an owner-only 0700 directory, reproduce the failure, and send the resulting debug log to the VM developers"
}

func hostPathError(summary, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	reason := "filesystem operation failed"
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
		reason = "permission denied"
	} else if errors.Is(cause, os.ErrNotExist) {
		code = diagnostic.CodeNotFound
		reason = "not found"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "reason", Value: reason}},
		Hint:   "inspect the path ownership and permissions before retrying", Cause: cause,
	}
}

func (m *SetupManager) installFile(ctx context.Context, description, path string, data []byte, mode os.FileMode) error {
	return action.Do(ctx, description, func() error {
		return m.installFileAtomic(path, data, mode)
	})
}

func (m *SetupManager) installFileAtomic(path string, data []byte, mode os.FileMode) (returnErr error) {
	path = m.target(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- installed host paths are intentionally publicly traversable
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".vm-install-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() {
		if cleanupErr := os.Remove(temporary); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = diagnostic.WithRelated(returnErr, cleanupErr)
		}
	}()
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(temporary, mode); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func (m *SetupManager) removeFile(ctx context.Context, description, path string) error {
	return action.Do(ctx, description, func() error {
		err := os.Remove(m.target(path))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	})
}

func (m *SetupManager) appArmorABI4Available() (bool, error) {
	available, err := m.pathExists(appArmorABI4Path)
	if err != nil {
		return false, hostPathError("AppArmor policy ABI could not be inspected", appArmorABI4Path, err)
	}
	if available {
		return true, nil
	}
	restricted, err := m.appArmorUserNamespaceRestrictionEnabled()
	if err != nil {
		return false, err
	}
	if restricted {
		cause := fmt.Errorf("required AppArmor policy ABI is missing: %w", os.ErrNotExist)
		return false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "AppArmor user namespace policy is unavailable",
			Fields: []diagnostic.Field{{Label: "expected path", Value: appArmorABI4Path}, {Label: "user namespace restriction", Value: "enabled"}},
			Hint:   "reinstall the apparmor package, then retry host setup", Cause: cause,
		}
	}
	return false, nil
}

func (m *SetupManager) appArmorUserNamespaceRestrictionEnabled() (bool, error) {
	data, err := os.ReadFile(m.target(appArmorRestrictionPath))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, hostPathError("AppArmor user namespace restriction could not be inspected", appArmorRestrictionPath, err)
	}
	switch value := strings.TrimSpace(string(data)); value {
	case "0":
		return false, nil
	case "1":
		return true, nil
	default:
		cause := fmt.Errorf("unexpected restriction value %q", value)
		return false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "AppArmor user namespace restriction is invalid",
			Fields: []diagnostic.Field{{Label: "expected path", Value: appArmorRestrictionPath}, {Label: "expected value", Value: "0 or 1"}}, Cause: cause,
		}
	}
}

func (m *SetupManager) pathExists(path string) (bool, error) {
	_, err := m.stat(m.target(path))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (m *SetupManager) target(path string) string {
	if m.Root == "" || m.Root == "/" {
		return path
	}
	return filepath.Join(m.Root, strings.TrimPrefix(path, "/"))
}

func (m *SetupManager) apt() toolapt.Client {
	if m.Apt != nil {
		return m.Apt
	}
	return toolapt.NewLive(m.Stdout, m.Stderr)
}

func (m *SetupManager) aptRepository() toolaptrepository.Client {
	if m.AptRepository != nil {
		return m.AptRepository
	}
	return toolaptrepository.NewLive(m.Root)
}

func (m *SetupManager) appArmor() toolapparmor.Client {
	if m.AppArmor != nil {
		return m.AppArmor
	}
	return toolapparmor.NewLive(m.Stdout, m.Stderr)
}

func (m *SetupManager) udev() tooludev.Client {
	if m.Udev != nil {
		return m.Udev
	}
	return tooludev.NewLive(m.Stdout, m.Stderr)
}

func (m *SetupManager) modules() toolmodule.Client {
	if m.Modules != nil {
		return m.Modules
	}
	return toolmodule.NewLive(m.Stdout, m.Stderr)
}

func (m *SetupManager) acl() toolacl.Client {
	if m.ACL != nil {
		return m.ACL
	}
	return toolacl.NewLive(m.Stdout, m.Stderr)
}

func (m *SetupManager) effectiveUID() int {
	if m.EffectiveUID != nil {
		return m.EffectiveUID()
	}
	return os.Geteuid()
}

func (m *SetupManager) realUID() int {
	if m.RealUID != nil {
		return m.RealUID()
	}
	return os.Getuid()
}

func (m *SetupManager) getenv(name string) string {
	if m.Getenv != nil {
		return m.Getenv(name)
	}
	return os.Getenv(name)
}

func (m *SetupManager) executable() (string, error) {
	if m.Executable != nil {
		return m.Executable()
	}
	return os.Executable()
}

func (m *SetupManager) stat(path string) (os.FileInfo, error) {
	if m.Stat != nil {
		return m.Stat(path)
	}
	return os.Stat(path)
}

func appArmorProfile(name, attachment string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(attachment)
	comment := "# Ubuntu 24.04+ executable-specific opt-in for vm's rootless network namespace."
	if name == "vm-dev" {
		comment = "# Development-only opt-in for this exact checkout-local vm executable."
	}
	return fmt.Sprintf(`%s
abi <abi/4.0>,
include <tunables/global>

profile %s "%s" flags=(unconfined) {
  userns,

  include if exists <local/%s>
}
`, comment, name, escaped, name)
}

const udevRule = `# QEMU opens these devices after entering vm's one-ID user namespace.
ACTION=="add|change", SUBSYSTEM=="misc", KERNEL=="kvm", RUN+="/usr/bin/setfacl -m u:@VM_UID@:rw $env{DEVNAME}"
ACTION=="add|change", SUBSYSTEM=="misc", KERNEL=="vhost-vsock", RUN+="/usr/bin/setfacl -m u:@VM_UID@:rw $env{DEVNAME}"
`

func (m *SetupManager) installQEMU(ctx context.Context) error {
	if m.QEMURuntimePath != "" {
		_, err := nativeqemu.Activate(ctx, m.target(nativeqemu.Root), m.QEMURuntimePath, m.QEMURuntimeBuildID)
		return err
	}
	if m.QEMUPrebuiltURL != "" {
		_, err := nativeqemu.InstallArchive(ctx, m.target(nativeqemu.Root), m.QEMUPrebuiltURL, m.QEMUPrebuiltSHA256, m.QEMURuntimeBuildID)
		return err
	}
	return (nativeqemu.Installer{Root: m.target(nativeqemu.Root), Builder: m.qemuBuilder()}).Install(ctx)
}
func (m *SetupManager) qemuBuilder() native.Builder {
	return native.Builder{Stdout: m.Stderr, Stderr: m.Stderr, SourceURL: m.NativeQEMUSourceURL, QMPWheelURL: m.NativeQEMUQMPWheelURL, SourceSHA256: m.NativeQEMUSourceSHA256, QMPSHA256: m.NativeQEMUQMPSHA256}
}
func (m *SetupManager) BuildQEMU(ctx context.Context, root string) (string, error) {
	if root == "" {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "QEMU build output directory is required"}
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	builder := m.qemuBuilder()
	if err := (nativeqemu.Installer{Root: root, Builder: builder, NoActivate: true}).Install(ctx); err != nil {
		return "", err
	}
	return filepath.Join(root, builder.BuildID()), nil
}
func (m *SetupManager) UseQEMU(ctx context.Context, path, id string) (string, error) {
	if id == "" {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "QEMU runtime build ID is required"}
	}
	return nativeqemu.Activate(ctx, m.target(nativeqemu.Root), path, id)
}
