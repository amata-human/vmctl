// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	toolacl "github.com/NVIDIA/vmctl/internal/clients/acl"
	acldry "github.com/NVIDIA/vmctl/internal/clients/acl/dryrun"
	toolapparmor "github.com/NVIDIA/vmctl/internal/clients/apparmor"
	apparmordry "github.com/NVIDIA/vmctl/internal/clients/apparmor/dryrun"
	"github.com/NVIDIA/vmctl/internal/clients/apt"
	aptdry "github.com/NVIDIA/vmctl/internal/clients/apt/dryrun"
	"github.com/NVIDIA/vmctl/internal/clients/aptrepository"
	aptrepositorydry "github.com/NVIDIA/vmctl/internal/clients/aptrepository/dryrun"
	moduledry "github.com/NVIDIA/vmctl/internal/clients/module/dryrun"
	toolrpm "github.com/NVIDIA/vmctl/internal/clients/rpm"
	udevdry "github.com/NVIDIA/vmctl/internal/clients/udev/dryrun"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type setupTools struct {
	apt        *aptdry.Client
	repository *aptrepositorydry.Client
	apparmor   *apparmordry.Client
	udev       *udevdry.Client
	modules    *moduledry.Client
	acl        *acldry.Client
	dnf        *fakeRPMClient
	yum        *fakeRPMClient
}

type fakeRPMClient struct {
	available      bool
	updated        bool
	packages       [][]string
	crbEnabled     *bool
	crbEnableCalls int
}

func (c *fakeRPMClient) Available() (bool, error) { return c.available, nil }
func (c *fakeRPMClient) Update(context.Context) error {
	c.updated = true
	return nil
}
func (c *fakeRPMClient) Install(_ context.Context, packages []string) error {
	c.packages = append(c.packages, append([]string(nil), packages...))
	return nil
}
func (c *fakeRPMClient) CRBStatus(context.Context) (bool, bool, error) {
	if c.crbEnabled == nil {
		return true, true, nil
	}
	return true, *c.crbEnabled, nil
}
func (c *fakeRPMClient) EnableCRB(context.Context) error { c.crbEnableCalls++; return nil }

var _ toolrpm.Client = (*fakeRPMClient)(nil)

type hostFailWriter struct{ err error }

func (w hostFailWriter) Write([]byte) (int, error) { return 0, w.err }

type aclClientFunc func(context.Context, int, []string) error

func (f aclClientFunc) GrantReadWrite(ctx context.Context, userID int, paths []string) error {
	return f(ctx, userID, paths)
}

type appArmorAvailabilityClient struct{ err error }

func (c appArmorAvailabilityClient) Available() (bool, error) { return false, c.err }
func (appArmorAvailabilityClient) Reload(context.Context, string) error {
	return nil
}

type appArmorReloadClient struct{ err error }

func (appArmorReloadClient) Available() (bool, error)               { return true, nil }
func (c appArmorReloadClient) Reload(context.Context, string) error { return c.err }

type aptAvailabilityClient struct{ err error }

func (c aptAvailabilityClient) Available() (bool, error)   { return false, c.err }
func (aptAvailabilityClient) Update(context.Context) error { return nil }
func (aptAvailabilityClient) Install(context.Context, []string) error {
	return nil
}

type aptOperationClient struct {
	updateErr     error
	installErr    error
	installEffect func() error
}

func (aptOperationClient) Available() (bool, error)       { return true, nil }
func (c aptOperationClient) Update(context.Context) error { return c.updateErr }
func (c aptOperationClient) Install(context.Context, []string) error {
	if c.installEffect != nil {
		if err := c.installEffect(); err != nil {
			return err
		}
	}
	return c.installErr
}

func testSetupManager(t *testing.T, root string, stdout *bytes.Buffer) (*SetupManager, setupTools) {
	t.Helper()
	executable := filepath.Join(t.TempDir(), "vm")
	if err := os.WriteFile(executable, []byte("test-vm-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	abiPath := filepath.Join(root, "etc/apparmor.d/abi/4.0")
	if err := os.MkdirAll(filepath.Dir(abiPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abiPath, []byte("test AppArmor ABI 4.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	osReleasePath := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(osReleasePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(osReleasePath, []byte("ID=ubuntu\nVERSION_CODENAME=noble\nUBUNTU_CODENAME=noble\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := setupTools{
		apt: aptdry.New(), repository: aptrepositorydry.New(), apparmor: apparmordry.New(), udev: udevdry.New(), modules: moduledry.New(), acl: acldry.New(),
		dnf: &fakeRPMClient{}, yum: &fakeRPMClient{},
	}
	manager := &SetupManager{
		InstallNative: func(context.Context) error { return nil },
		Stdout:        stdout, Stderr: &bytes.Buffer{},
		Stdin: strings.NewReader(""),
		Apt:   tools.apt, AptRepository: tools.repository, DNF: tools.dnf, YUM: tools.yum,
		AppArmor: tools.apparmor, Udev: tools.udev, Modules: tools.modules, ACL: tools.acl,
		GOOS: "linux", GOARCH: runtime.GOARCH, Root: root,
		Executable:   func() (string, error) { return executable, nil },
		EffectiveUID: func() int { return 0 }, RealUID: func() int { return 0 },
		Getenv: func(name string) string {
			if name == "SUDO_UID" {
				return "1000"
			}
			return ""
		},
		Stat:         os.Stat,
		InstallPasst: func(context.Context) error { return nil },
	}
	return manager, tools
}

func TestSetupPromptsBeforeEnablingCRB(t *testing.T) {
	for _, test := range []struct {
		name, answer        string
		acceptAll, declined bool
	}{
		{name: "yes", answer: "y\n"}, {name: "default no", answer: "n\n", declined: true}, {name: "accept all", acceptAll: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, tools := testSetupManager(t, t.TempDir(), &bytes.Buffer{})
			manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: errors.New("apt-get is unavailable")}}
			tools.dnf.available = true
			no := false
			tools.dnf.crbEnabled = &no
			var stdout bytes.Buffer
			manager.Stdout = &stdout
			manager.Stdin = strings.NewReader(test.answer)
			manager.InstallNative = func(context.Context) error { return nil }
			manager.InstallPasst = func(context.Context) error { return nil }
			err := manager.Setup(t.Context(), SetupOptions{Apply: true, NativeDevices: true, UserID: 1000, AcceptAll: test.acceptAll})
			if test.declined {
				if err == nil || !strings.Contains(err.Error(), "CRB repository enablement was declined") {
					t.Fatalf("Setup() error = %v", err)
				}
				if tools.dnf.updated || tools.dnf.crbEnableCalls != 0 {
					t.Fatalf("declined prompt mutated RPM state: updated=%v enabled calls=%d", tools.dnf.updated, tools.dnf.crbEnableCalls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tools.dnf.crbEnableCalls != 1 || !strings.Contains(stdout.String(), "future package installs and updates") {
				t.Fatalf("CRB calls=%d output=%q", tools.dnf.crbEnableCalls, stdout.String())
			}
			if len(tools.dnf.packages) == 0 || !reflect.DeepEqual(tools.dnf.packages[0], []string{"dnf-plugins-core"}) {
				t.Fatalf("repository management dependencies = %#v", tools.dnf.packages)
			}
			if !test.acceptAll && !strings.Contains(stdout.String(), "Enable CRB now? [y/N]") {
				t.Fatalf("confirmation missing from output: %q", stdout.String())
			}
		})
	}
}

func TestSetupDryRunDoesNotPromptOrEnableCRB(t *testing.T) {
	manager, tools := testSetupManager(t, t.TempDir(), &bytes.Buffer{})
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: errors.New("apt-get is unavailable")}}
	tools.dnf.available = true
	no := false
	tools.dnf.crbEnabled = &no

	var stdout bytes.Buffer
	manager.Stdout = &stdout
	manager.Stdin = strings.NewReader("y\n")
	err := manager.Setup(t.Context(), SetupOptions{NativeDevices: true, UserID: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if tools.dnf.crbEnableCalls != 0 || tools.dnf.updated {
		t.Fatalf("dry run mutated RPM state: enabled calls=%d updated=%v", tools.dnf.crbEnableCalls, tools.dnf.updated)
	}
	if strings.Contains(stdout.String(), "Enable CRB now?") || !strings.Contains(stdout.String(), "No changes made.") {
		t.Fatalf("dry-run output = %q", stdout.String())
	}
}

func TestDependenciesReportDoesNotMutate(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	if err := manager.Dependencies(t.Context(), false, false); err != nil {
		t.Fatal(err)
	}
	if len(tools.apt.Actions()) != 0 || len(tools.repository.Actions()) != 0 || !strings.Contains(stdout.String(), "wireguard-tools") ||
		!strings.Contains(stdout.String(), "packer") || !strings.Contains(stdout.String(), "Required package repository: hashicorp") || !strings.Contains(stdout.String(), "No changes made") {
		t.Fatalf("apt actions = %#v, repository actions = %#v, output = %q", tools.apt.Actions(), tools.repository.Actions(), stdout.String())
	}
}

func TestDependenciesNativeDevicesPlansAndInstallsQEMU(t *testing.T) {
	t.Run("dry run", func(t *testing.T) {
		var stdout bytes.Buffer
		manager, tools := testSetupManager(t, t.TempDir(), &stdout)
		if err := manager.DependenciesWithNativeDevices(t.Context(), false, false, true, false); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"libslirp-dev", "libusbredirparser-dev", "libfdt-dev", "--native-devices", "Native QEMU:"} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("dependency plan %q does not contain %q", stdout.String(), want)
			}
		}
		if len(tools.apt.Actions()) != 0 {
			t.Fatalf("dry run changed apt state: %#v", tools.apt.Actions())
		}
	})

	t.Run("install", func(t *testing.T) {
		var stdout bytes.Buffer
		manager, tools := testSetupManager(t, t.TempDir(), &stdout)
		var installed bool
		manager.InstallNative = func(context.Context) error { installed = true; return nil }
		if err := manager.DependenciesWithNativeDevices(t.Context(), true, false, true, false); err != nil {
			t.Fatal(err)
		}
		if !installed {
			t.Fatal("native QEMU installer was not called")
		}
		actions := tools.apt.Actions()
		if len(actions) != 2 || actions[0].Operation != apt.OperationUpdate || actions[1].Operation != apt.OperationInstall {
			t.Fatalf("apt actions = %#v, want one update and one install", actions)
		}
		packages := strings.Join(actions[1].Packages, " ")
		for _, want := range []string{"libslirp-dev", "libusbredirparser-dev", "libfdt-dev", "meson", "ninja-build"} {
			if !strings.Contains(packages, want) {
				t.Errorf("installed package list %q does not contain %q", packages, want)
			}
		}
	})
}

func TestDependenciesNativeDevicesAcceptsCRBForContainerBuild(t *testing.T) {
	manager, tools := testSetupManager(t, t.TempDir(), &bytes.Buffer{})
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: errors.New("apt-get is unavailable")}}
	tools.dnf.available = true
	no := false
	tools.dnf.crbEnabled = &no
	manager.InstallNative = func(context.Context) error { return nil }

	if err := manager.DependenciesWithNativeDevices(t.Context(), true, false, true, true); err != nil {
		t.Fatal(err)
	}
	if tools.dnf.crbEnableCalls != 1 {
		t.Fatalf("CRB enable calls = %d, want 1", tools.dnf.crbEnableCalls)
	}
	if len(tools.dnf.packages) < 2 || !reflect.DeepEqual(tools.dnf.packages[0], []string{"dnf-plugins-core"}) {
		t.Fatalf("RPM package installs = %#v, want repository tooling first", tools.dnf.packages)
	}
}

func TestDependenciesSelectDNFAndUseRPMPackageNames(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	cause := errors.New("apt-get is unavailable")
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: cause}}
	tools.dnf.available = true
	manager.InstallPasst = func(context.Context) error { return nil }

	if err := manager.Dependencies(t.Context(), true, false); err != nil {
		t.Fatal(err)
	}

	if !tools.dnf.updated || len(tools.dnf.packages) != 1 {
		t.Fatalf("dnf updated=%v package installs=%#v", tools.dnf.updated, tools.dnf.packages)
	}
	packages := strings.Join(tools.dnf.packages[0], " ")
	for _, want := range []string{"qemu-kvm-core", "qemu-img", "iproute", "openssh-clients", "gcc", "gcc-c++", "packer", "swtpm", "swtpm-tools"} {
		if !strings.Contains(packages, want) {
			t.Errorf("RPM package list %q does not contain %q", packages, want)
		}
	}
	if strings.Contains(packages, "build-essential") || len(tools.apt.Actions()) != 0 {
		t.Fatalf("RPM package list or apt actions are incorrect: %q %#v", packages, tools.apt.Actions())
	}
	repository, err := os.ReadFile(filepath.Join(root, "etc/yum.repos.d/hashicorp.repo"))
	if err != nil || !strings.Contains(string(repository), "rpm.releases.hashicorp.com") {
		t.Fatalf("HashiCorp RPM repository = %q, err = %v", repository, err)
	}
	repositoryDirInfo, err := os.Stat(filepath.Join(root, "etc/yum.repos.d"))
	if err != nil {
		t.Fatalf("stat HashiCorp repository directory: %v", err)
	}
	if repositoryDirInfo.Mode().Perm()&^0o750 != 0 {
		t.Fatalf("HashiCorp repository directory mode = %v; want permissions no broader than 0750", repositoryDirInfo.Mode().Perm())
	}
	repositoryInfo, err := os.Stat(filepath.Join(root, "etc/yum.repos.d/hashicorp.repo"))
	if err != nil {
		t.Fatalf("stat HashiCorp repository file: %v", err)
	}
	if repositoryInfo.Mode().Perm()&^0o600 != 0 {
		t.Fatalf("HashiCorp repository file mode = %v; want permissions no broader than 0600", repositoryInfo.Mode().Perm())
	}
}

func TestPackageManagerPrefersDNFToYUM(t *testing.T) {
	manager, tools := testSetupManager(t, t.TempDir(), &bytes.Buffer{})
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: errors.New("apt-get is unavailable")}}
	tools.dnf.available = true
	tools.yum.available = true

	selected, err := manager.packageManager()
	if err != nil || selected.name != "dnf" {
		t.Fatalf("selected package manager = %#v, err = %v", selected, err)
	}
}

func TestHostSetupSelectsDNFAndInstallsNativeRPMDependencies(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: errors.New("apt-get is unavailable")}}
	tools.dnf.available = true
	manager.InstallPasst = func(context.Context) error { return nil }
	manager.InstallNative = func(context.Context) error { return nil }

	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, NativeDevices: true, UserID: 1000}); err != nil {
		t.Fatal(err)
	}
	if !tools.dnf.updated || len(tools.dnf.packages) != 2 {
		t.Fatalf("dnf updated=%v package installs=%#v", tools.dnf.updated, tools.dnf.packages)
	}
	runtimePackages := strings.Join(tools.dnf.packages[0], " ")
	nativePackages := strings.Join(tools.dnf.packages[1], " ")
	for _, want := range []string{"qemu-kvm-core", "packer"} {
		if !strings.Contains(runtimePackages, want) {
			t.Errorf("RPM runtime package list %q does not contain %q", runtimePackages, want)
		}
	}
	for _, want := range []string{"bzip2", "meson", "ninja-build", "python3-pip", "python3-wheel", "python3-setuptools", "glib2-devel", "pixman-devel", "libfdt-devel", "libslirp-devel", "usbredir-devel"} {
		if !strings.Contains(nativePackages, want) {
			t.Errorf("RPM native package list %q does not contain %q", nativePackages, want)
		}
	}
	if strings.Contains(nativePackages, "libglib2.0-dev") || len(tools.apt.Actions()) != 0 {
		t.Fatalf("RPM setup selected Debian dependencies or invoked apt: %q %#v", nativePackages, tools.apt.Actions())
	}
}

func TestPackageManagerUsesYUMWhenDNFIsAbsent(t *testing.T) {
	manager, tools := testSetupManager(t, t.TempDir(), &bytes.Buffer{})
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: errors.New("apt-get is unavailable")}}
	tools.yum.available = true

	selected, err := manager.packageManager()
	if err != nil || selected.name != "yum" {
		t.Fatalf("selected package manager = %#v, err = %v", selected, err)
	}
}

func TestHostSetupReportsMissingPackageManagersAsUnsupportedOS(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("apt-get is unavailable")
	clientErr := &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: cause}
	manager.Apt = aptAvailabilityClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{})

	want := "this host OS isn't supported\n" +
		"  expected executable: apt-get, dnf, or yum\n" +
		"  stage: locate package manager"
	if err == nil || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestHostSetupDoesNotRequireAptGetWhenDependenciesAreSkipped(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("apt-get is unavailable")
	manager.Apt = aptAvailabilityClient{err: &apt.Error{Operation: apt.OperationAvailable, Sentinel: apt.ErrOperationNotSupported, Cause: cause}}

	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true}); err != nil {
		t.Fatalf("Setup() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/local/bin/vm")); err != nil {
		t.Fatalf("installed vm binary: %v", err)
	}
}

func TestHostSetupReportsAptLookupResourceAndInternalFailures(t *testing.T) {
	tests := []struct {
		name     string
		sentinel error
		cause    error
		code     diagnostic.Code
		want     string
	}{
		{
			name: "resource exhausted", sentinel: apt.ErrResourceExhausted, cause: errors.New("too many open files"), code: diagnostic.CodeUnavailable,
			want: "the host is temporarily out of resources\n  stage: locate apt-get\n  system error: apt.available: too many open files",
		},
		{
			name: "local resource", sentinel: apt.ErrLocalResource, cause: errors.New("input/output error"), code: diagnostic.CodeUnavailable,
			want: "a local host resource failed\n  stage: locate apt-get\n  system error: apt.available: input/output error",
		},
		{
			name: "internal failure", sentinel: apt.ErrFailure, cause: errors.New("invalid lookup state"), code: diagnostic.CodeInternal,
			want: "this is a VM bug\n  stage: locate apt-get\n  system error: apt.available: invalid lookup state\n  hint: send this error and debug output to the VM developers",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			clientErr := &apt.Error{Operation: apt.OperationAvailable, Sentinel: test.sentinel, Cause: test.cause}
			manager.Apt = aptAvailabilityClient{err: clientErr}

			err := manager.Setup(t.Context(), SetupOptions{})

			if !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, test.code) || err.Error() != test.want {
				t.Fatalf("Setup() error = %q, want %q", err, test.want)
			}
		})
	}
}

func TestDependenciesReportsOutputFailure(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("closed output")
	manager.Stdout = hostFailWriter{err: cause}

	err := manager.Dependencies(t.Context(), false, false)
	if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("Dependencies() error = %v", err)
	}
	if got, want := err.Error(), "host setup output could not be written\n  stream: standard output\n  system error: closed output"; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if len(tools.apt.Actions()) != 0 {
		t.Fatalf("apt actions = %#v, want none", tools.apt.Actions())
	}
}

func TestDependenciesReportsAptContextFailureByOperationAndExecutionStage(t *testing.T) {
	tests := []struct {
		name      string
		operation apt.Operation
		started   bool
		cause     error
		code      diagnostic.Code
		summary   string
		stage     string
		hint      string
	}{
		{
			name: "update timeout before start", operation: apt.OperationUpdate, cause: context.DeadlineExceeded, code: diagnostic.CodeTimeout,
			summary: "package metadata update timed out before it started", stage: "update package metadata", hint: "try the same host-dependencies command again",
		},
		{
			name: "install canceled after start", operation: apt.OperationInstall, started: true, cause: context.Canceled, code: diagnostic.CodeUnavailable,
			summary: "host dependency installation was canceled after it started", stage: "install required packages",
			hint: "rerun the same host-dependencies command; if apt reports interrupted package configuration, follow its `dpkg --configure -a` recovery instruction",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			clientErr := &apt.Error{Operation: test.operation, Started: test.started, Sentinel: apt.ErrContextCanceled, Cause: test.cause}
			client := aptOperationClient{}
			if test.operation == apt.OperationUpdate {
				client.updateErr = clientErr
			} else {
				client.installErr = clientErr
			}
			manager.Apt = client

			err := manager.Dependencies(t.Context(), true, false)

			want := test.summary + "\n" +
				"  package manager: apt-get\n" +
				"  stage: " + test.stage + "\n" +
				"  hint: " + test.hint
			if !errors.Is(err, apt.ErrContextCanceled) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, test.code) || err.Error() != want {
				t.Fatalf("Dependencies() error = %q, want %q", err, want)
			}
		})
	}
}

func TestDependenciesReportsAptLockAndNetworkFailures(t *testing.T) {
	tests := []struct {
		name      string
		operation apt.Operation
		sentinel  error
		reason    string
		summary   string
		stage     string
		hint      string
	}{
		{
			name: "update lock held", operation: apt.OperationUpdate, sentinel: apt.ErrRetry,
			reason:  "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 1234 (apt-get)",
			summary: "package metadata update should be retried", stage: "update package metadata",
			hint: "retry the same host-dependencies command after the reported condition clears",
		},
		{
			name: "install network failure", operation: apt.OperationInstall, sentinel: apt.ErrNetworkUnavailable,
			reason:  "E: Failed to fetch package: Temporary failure resolving 'archive.ubuntu.com'",
			summary: "package repositories could not be reached", stage: "install required packages",
			hint: "check network connectivity, DNS, and proxy configuration, then retry",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			cause := errors.New("exit status 100")
			clientErr := &apt.Error{Operation: test.operation, Started: true, Sentinel: test.sentinel, Reason: test.reason, Cause: cause}
			client := aptOperationClient{}
			if test.operation == apt.OperationUpdate {
				client.updateErr = clientErr
			} else {
				client.installErr = clientErr
			}
			manager.Apt = client

			err := manager.Dependencies(t.Context(), true, false)

			want := test.summary + "\n" +
				"  package manager: apt-get\n" +
				"  stage: " + test.stage + "\n" +
				"  reason: " + test.reason + "\n" +
				"  hint: " + test.hint
			if !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Dependencies() error = %q, want %q", err, want)
			}
		})
	}
}

func TestDependenciesReportsRetryableAptBusyAndSignalFailures(t *testing.T) {
	tests := []struct {
		name      string
		operation apt.Operation
		sentinel  error
		traits    []error
		reason    string
		summary   string
		stage     string
	}{
		{
			name: "update executable busy", operation: apt.OperationUpdate, sentinel: apt.ErrLocalResource,
			traits: []error{apt.ErrRetry}, reason: "the apt-get executable is temporarily busy",
			summary: "a local host resource failed", stage: "update package metadata",
		},
		{
			name: "install interrupted by signal", operation: apt.OperationInstall, sentinel: apt.ErrRetry,
			reason:  "the apt-get process ended with signal: terminated",
			summary: "host dependency installation should be retried", stage: "install required packages",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			cause := errors.New("apt-get interrupted")
			clientErr := &apt.Error{Operation: test.operation, Started: test.operation == apt.OperationInstall, Sentinel: test.sentinel, Traits: test.traits, Reason: test.reason, Cause: cause}
			client := aptOperationClient{}
			if test.operation == apt.OperationUpdate {
				client.updateErr = clientErr
			} else {
				client.installErr = clientErr
			}
			manager.Apt = client

			err := manager.Dependencies(t.Context(), true, false)

			want := test.summary + "\n" +
				"  package manager: apt-get\n" +
				"  stage: " + test.stage + "\n" +
				"  reason: " + test.reason + "\n" +
				"  hint: retry the same host-dependencies command after the reported condition clears"
			if !errors.Is(err, apt.ErrRetry) || !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Dependencies() error = %q, want %q", err, want)
			}
		})
	}
}

func TestDependenciesWarnsAndContinuesAfterInformationalAptFailure(t *testing.T) {
	tests := []struct {
		name      string
		operation apt.Operation
		summary   string
	}{
		{name: "update", operation: apt.OperationUpdate, summary: "package metadata was updated, but subprocess reporting failed"},
		{name: "install", operation: apt.OperationInstall, summary: "host dependencies were installed, but subprocess reporting failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			stderr := manager.Stderr.(*bytes.Buffer)
			cause := errors.New("output stream closed")
			clientErr := &apt.Error{Operation: test.operation, Started: true, Sentinel: apt.ErrInformational, Cause: cause}
			client := aptOperationClient{}
			if test.operation == apt.OperationUpdate {
				client.updateErr = clientErr
			} else {
				client.installErr = clientErr
			}
			manager.Apt = client

			err := manager.Dependencies(t.Context(), true, false)

			wantWarning := "warning: " + test.summary + "\n" +
				"  " + string(test.operation) + ": output stream closed\n"
			if err != nil || stderr.String() != wantWarning || !strings.Contains(stdout.String(), "Required host dependencies installed") {
				t.Fatalf("Dependencies() error = %v, stderr = %q, stdout = %q", err, stderr.String(), stdout.String())
			}
		})
	}
}

func TestDependenciesReportsAptRecoveryAndRepositoryFailures(t *testing.T) {
	tests := []struct {
		name      string
		operation apt.Operation
		sentinel  error
		reason    string
		summary   string
		stage     string
		hint      string
	}{
		{
			name: "install recovery required", operation: apt.OperationInstall, sentinel: apt.ErrPackageStateRecoveryRequired,
			reason:  "E: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.",
			summary: "package-manager recovery is required", stage: "install required packages",
			hint: "run `sudo dpkg --configure -a`, then retry the same host-dependencies command",
		},
		{
			name: "update repository configuration", operation: apt.OperationUpdate, sentinel: apt.ErrRepositoryConfiguration,
			reason:  "E: The repository 'http://example.invalid stable Release' does not have a Release file.",
			summary: "apt repository configuration is invalid", stage: "update package metadata",
			hint: "repair apt sources and signing keys, then retry the same host-dependencies command",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			cause := errors.New("exit status 100")
			clientErr := &apt.Error{Operation: test.operation, Started: true, Sentinel: test.sentinel, Reason: test.reason, Cause: cause}
			client := aptOperationClient{}
			if test.operation == apt.OperationUpdate {
				client.updateErr = clientErr
			} else {
				client.installErr = clientErr
			}
			manager.Apt = client

			err := manager.Dependencies(t.Context(), true, false)

			want := test.summary + "\n" +
				"  package manager: apt-get\n" +
				"  stage: " + test.stage + "\n" +
				"  reason: " + test.reason + "\n" +
				"  hint: " + test.hint
			if !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Dependencies() error = %q, want %q", err, want)
			}
		})
	}
}

func TestDependenciesReportsUnsupportedPackagesAndBrokenDependencies(t *testing.T) {
	tests := []struct {
		name     string
		sentinel error
		reason   string
		summary  string
		hint     string
	}{
		{
			name: "required package unavailable", sentinel: apt.ErrOperationNotSupported,
			reason:  "E: Package 'qemu-utils' has no installation candidate",
			summary: "this host OS isn't supported",
		},
		{
			name: "broken dependencies", sentinel: apt.ErrDependencyResolution,
			reason:  "E: Unmet dependencies. Try 'apt --fix-broken install' with no packages (or specify a solution).",
			summary: "package dependencies are broken",
			hint:    "run `sudo apt-get --fix-broken install`, then retry the same host-dependencies command",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			cause := errors.New("exit status 100")
			clientErr := &apt.Error{Operation: apt.OperationInstall, Started: true, Sentinel: test.sentinel, Reason: test.reason, Cause: cause}
			manager.Apt = aptOperationClient{installErr: clientErr}

			err := manager.Dependencies(t.Context(), true, false)

			want := test.summary + "\n" +
				"  package manager: apt-get\n" +
				"  stage: install required packages\n" +
				"  reason: " + test.reason
			if test.hint != "" {
				want += "\n  hint: " + test.hint
			}
			if !errors.Is(err, test.sentinel) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Dependencies() error = %q, want %q", err, want)
			}
		})
	}
}

func TestDependenciesReportsAptPermissionDenial(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("exit status 100")
	reason := "E: Could not open lock file /var/lib/apt/lists/lock - open (13: Permission denied)"
	clientErr := &apt.Error{Operation: apt.OperationUpdate, Started: true, Sentinel: apt.ErrPermissionDenied, Reason: reason, Cause: cause}
	manager.Apt = aptOperationClient{updateErr: clientErr}

	err := manager.Dependencies(t.Context(), true, false)

	want := "package metadata update was denied\n" +
		"  package manager: apt-get\n" +
		"  stage: update package metadata\n" +
		"  reason: " + reason + "\n" +
		"  hint: run host setup as host root outside a restricted container or user namespace"
	if !errors.Is(err, apt.ErrPermissionDenied) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodePermission) || err.Error() != want {
		t.Fatalf("Dependencies() error = %q, want %q", err, want)
	}
}

func TestDependenciesReportsReadOnlyPackageStateAsUnsupported(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("exit status 100")
	reason := "dpkg: error: unable to create new file '/var/lib/dpkg/status-new': Read-only file system"
	clientErr := &apt.Error{Operation: apt.OperationInstall, Started: true, Sentinel: apt.ErrOperationNotSupported, Reason: reason, Cause: cause}
	manager.Apt = aptOperationClient{installErr: clientErr}

	err := manager.Dependencies(t.Context(), true, false)

	want := "this host OS isn't supported\n" +
		"  package manager: apt-get\n" +
		"  stage: install required packages\n" +
		"  reason: " + reason
	if !errors.Is(err, apt.ErrOperationNotSupported) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Dependencies() error = %q, want %q", err, want)
	}
}

func TestDependenciesReportsAptInvocationResourceFailures(t *testing.T) {
	tests := []struct {
		name      string
		operation apt.Operation
		sentinel  error
		cause     error
		summary   string
		stage     string
	}{
		{
			name: "update resource exhausted", operation: apt.OperationUpdate, sentinel: apt.ErrResourceExhausted,
			cause: errors.New("too many open files"), summary: "the host is temporarily out of resources", stage: "update package metadata",
		},
		{
			name: "install local resource", operation: apt.OperationInstall, sentinel: apt.ErrLocalResource,
			cause: errors.New("input/output error"), summary: "a local host resource failed", stage: "install required packages",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			clientErr := &apt.Error{Operation: test.operation, Sentinel: test.sentinel, Cause: test.cause}
			client := aptOperationClient{}
			if test.operation == apt.OperationUpdate {
				client.updateErr = clientErr
			} else {
				client.installErr = clientErr
			}
			manager.Apt = client

			err := manager.Dependencies(t.Context(), true, false)

			want := test.summary + "\n" +
				"  package manager: apt-get\n" +
				"  stage: " + test.stage + "\n" +
				"  system error: " + string(test.operation) + ": " + test.cause.Error()
			if !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Dependencies() error = %q, want %q", err, want)
			}
		})
	}
}

func TestDependenciesPreservesAptResourceFailureOutput(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	reason := "dpkg: error: unable to create '/var/lib/dpkg/updates/tmp.i': No space left on device"
	underlying := errors.New("exit status 100")
	cause := fmt.Errorf("%s: %w", reason, underlying)
	clientErr := &apt.Error{Operation: apt.OperationInstall, Started: true, Sentinel: apt.ErrResourceExhausted, Reason: reason, Cause: cause}
	manager.Apt = aptOperationClient{installErr: clientErr}

	err := manager.Dependencies(t.Context(), true, false)

	want := "the host is temporarily out of resources\n" +
		"  package manager: apt-get\n" +
		"  stage: install required packages\n" +
		"  system error: apt.install: " + reason + ": exit status 100"
	if !errors.Is(err, apt.ErrResourceExhausted) || !errors.Is(err, underlying) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Dependencies() error = %q, want %q", err, want)
	}
}

func TestSetupDoesNotTreatDeviceInspectionFailureAsAbsence(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	inspectionErr := errors.New("device metadata unavailable")
	manager.Stat = func(path string) (os.FileInfo, error) {
		if strings.HasSuffix(path, "/dev/kvm") {
			return nil, inspectionErr
		}
		return nil, os.ErrNotExist
	}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true})
	if !errors.Is(err, inspectionErr) {
		t.Fatalf("Setup error = %v, want device inspection failure", err)
	}
	want := "VM device could not be inspected\n" +
		"  expected path: /dev/kvm\n" +
		"  reason: filesystem operation failed\n" +
		"  hint: inspect the path ownership and permissions before retrying"
	if got := err.Error(); got != want {
		t.Fatalf("Setup error = %q, want %q", got, want)
	}
	if len(tools.acl.Actions()) != 0 {
		t.Fatalf("ACL actions = %#v, want none", tools.acl.Actions())
	}
}

func TestSetupReportsUdevSettleFailure(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("udev queue remained busy")
	tools.udev.AddFault(udevdry.Fault{Occurrence: 2, Err: cause})

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "udev device events did not settle\n" +
		"  stage: wait for device rules\n" +
		"  hint: inspect udev and retry host setup"
	if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want || len(tools.acl.Actions()) != 0 {
		t.Fatalf("Setup() error = %q, want %q, ACL actions = %#v", err, want, tools.acl.Actions())
	}
}

func TestDependenciesInstallUsesAptSemantics(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	if err := manager.Dependencies(t.Context(), true, true); err != nil {
		t.Fatal(err)
	}
	actions := tools.apt.Actions()
	if len(actions) != 2 || actions[0].Operation != apt.OperationUpdate || actions[1].Operation != apt.OperationInstall {
		t.Fatalf("apt actions = %#v", actions)
	}
	installed := tools.apt.Installed()
	for _, name := range []string{"wireguard-tools", "packer", "swtpm", "swtpm-tools", "xorriso", "qemu-user-binfmt", "gcc-aarch64-linux-gnu"} {
		if !installed[name] {
			t.Fatalf("installed packages missing %q: %#v", name, installed)
		}
	}
	if installed["qemu-user-static"] {
		t.Fatalf("installed obsolete virtual package qemu-user-static: %#v", installed)
	}
	repositoryActions := tools.repository.Actions()
	if len(repositoryActions) != 4 || repositoryActions[0].Operation != aptrepository.OperationDownloadKey ||
		repositoryActions[1].Operation != aptrepository.OperationInstallKey || repositoryActions[2].Operation != aptrepository.OperationRemoveSource ||
		repositoryActions[3].Operation != aptrepository.OperationInstallSource {
		t.Fatalf("repository actions = %#v", repositoryActions)
	}
	if repository := tools.repository.Configured()["hashicorp"]; repository.Suite != "noble" || repository.Architecture != runtime.GOARCH {
		t.Fatalf("configured repository = %#v", repository)
	}
}

func TestDependenciesInstallRequiresRoot(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	manager.EffectiveUID = func() int { return 1000 }
	manager.RealUID = func() int { return 1000 }
	err := manager.Dependencies(t.Context(), true, false)
	if err == nil || !strings.Contains(err.Error(), "sudo") || len(tools.apt.Actions()) != 0 {
		t.Fatalf("Dependencies error = %v, actions = %#v", err, tools.apt.Actions())
	}
}

func TestDependenciesStopBeforeAptWhenRequiredRepositoryFails(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	tools.repository.AddFault(aptrepositorydry.Fault{
		Operation: aptrepository.OperationDownloadKey,
		Err:       aptrepository.ErrNetworkUnavailable,
	})

	err := manager.Dependencies(t.Context(), true, false)

	want := "required package repository could not be reached\n" +
		"  repository: hashicorp\n" +
		"  repository URI: https://apt.releases.hashicorp.com\n" +
		"  hint: check network connectivity, DNS, and proxy configuration, then retry"
	if !errors.Is(err, aptrepository.ErrNetworkUnavailable) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want ||
		len(tools.apt.Actions()) != 0 || len(tools.repository.Actions()) != 1 {
		t.Fatalf("error = %q, apt actions = %#v, repository actions = %#v", err, tools.apt.Actions(), tools.repository.Actions())
	}
}

func TestDependenciesRejectUnsupportedReleaseMetadataBeforeMutation(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := manager.Dependencies(t.Context(), true, false)

	if err == nil || !strings.Contains(err.Error(), "host release metadata is unsupported") || len(tools.apt.Actions()) != 0 || len(tools.repository.Actions()) != 0 {
		t.Fatalf("error = %v, apt actions = %#v, repository actions = %#v", err, tools.apt.Actions(), tools.repository.Actions())
	}
}

func TestDependenciesStopAfterInjectedUpdateFailure(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	tools.apt.AddFault(aptdry.Fault{Operation: apt.OperationUpdate, Point: aptdry.BeforeEffect, Err: errors.New("repository unavailable")})
	err := manager.Dependencies(t.Context(), true, false)
	if !errors.Is(err, apt.ErrFailure) || tools.apt.Updated() || len(tools.apt.Actions()) != 1 || len(tools.apt.Installed()) != 0 {
		t.Fatalf("error/effects = %v, updated %v, actions %#v, installed %#v", err, tools.apt.Updated(), tools.apt.Actions(), tools.apt.Installed())
	}
}

func TestDependenciesReportsInternalAptFailureAsDeveloperBug(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("invalid generated apt arguments")
	clientErr := &apt.Error{Operation: apt.OperationUpdate, Sentinel: apt.ErrFailure, Cause: cause}
	manager.Apt = aptOperationClient{updateErr: clientErr}

	err := manager.Dependencies(t.Context(), true, false)

	want := "this is a VM bug\n" +
		"  package manager: apt-get\n" +
		"  stage: update package metadata\n" +
		"  hint: set VM_SUBCOMMAND_DEBUG_DIR to an owner-only 0700 directory, reproduce the failure, and send the resulting debug log to the VM developers"
	if !errors.Is(err, apt.ErrFailure) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeInternal) || err.Error() != want {
		t.Fatalf("Dependencies() error = %q, want %q", err, want)
	}
}

func TestDependenciesPreservesUnrecognizedAptFailure(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	reason := "dpkg: error processing package qemu-system-x86 (--configure): post-installation script returned error exit status 1"
	underlying := errors.New("exit status 100")
	cause := fmt.Errorf("%s: %w", reason, underlying)
	clientErr := &apt.Error{Operation: apt.OperationInstall, Started: true, Sentinel: apt.ErrExternalToolFailure, Reason: reason, Cause: cause}
	manager.Apt = aptOperationClient{installErr: clientErr}

	err := manager.Dependencies(t.Context(), true, false)

	want := "apt-get failed\n" +
		"  package manager: apt-get\n" +
		"  stage: install required packages\n" +
		"  system error: apt.install: " + reason + ": exit status 100"
	if !errors.Is(err, apt.ErrExternalToolFailure) || !errors.Is(err, underlying) || diagnostic.IsCode(err, diagnostic.CodeInternal) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Dependencies() error = %q, want %q", err, want)
	}
}

func TestProductionSetupInstallsCurrentBinaryAndAppliesPolicies(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"dev/kvm", "dev/vhost-vsock"} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacyRulePath := filepath.Join(root, "etc/udev/rules.d/70-vm-uaccess-1000.rules")
	if err := os.MkdirAll(filepath.Dir(legacyRulePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyRulePath, []byte("obsolete rule"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true}); err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(filepath.Join(root, "usr/local/bin/vm"))
	if err != nil || string(binary) != "test-vm-binary" {
		t.Fatalf("installed binary = %q, %v", binary, err)
	}
	profilePath := filepath.Join(root, "etc/apparmor.d/usr.local.bin.vm")
	profile, err := os.ReadFile(profilePath)
	if err != nil || !strings.Contains(string(profile), "abi <abi/4.0>,") || !strings.Contains(string(profile), "  userns,") || !strings.Contains(string(profile), `profile usr.local.bin.vm "/usr/local/bin/vm"`) {
		t.Fatalf("AppArmor profile = %q, %v", profile, err)
	}
	rule, err := os.ReadFile(filepath.Join(root, "etc/udev/rules.d/99-vm-device-acl-1000.rules"))
	if err != nil || strings.Contains(string(rule), "@VM_UID@") || strings.Contains(string(rule), `TAG+="uaccess"`) || !strings.Contains(string(rule), "u:1000:rw") {
		t.Fatalf("udev rule = %q, %v", rule, err)
	}
	if _, err := os.Stat(legacyRulePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("obsolete udev rule still exists: %v", err)
	}
	udevActions := tools.udev.Actions()
	if !tools.apparmor.Loaded()[profilePath] || tools.udev.Reloads() != 1 || tools.udev.Settles() != 1 ||
		len(udevActions) != 2 || udevActions[0].Operation != "udev.reload-rules" || udevActions[1].Operation != "udev.settle" ||
		!tools.modules.Loaded()["vhost_vsock"] {
		t.Fatalf("host effects = AppArmor %#v, udev %#v, modules %#v", tools.apparmor.Loaded(), udevActions, tools.modules.Loaded())
	}
	grants := tools.acl.Grants()
	if len(grants) != 1 || grants[0].UserID != 1000 || len(grants[0].Paths) != 2 {
		t.Fatalf("ACL grants = %#v", grants)
	}
}

func TestProductionSetupSkipsUnsupportedAppArmorPolicyAndRemovesStaleProfile(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	abiPath := filepath.Join(root, "etc/apparmor.d/abi/4.0")
	if err := os.Remove(abiPath); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(root, "etc/apparmor.d/usr.local.bin.vm")
	if err := os.WriteFile(profilePath, []byte(appArmorProfile("usr.local.bin.vm", "/usr/local/bin/vm")), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(profilePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy AppArmor profile still exists: %v", err)
	}
	if len(tools.apparmor.Actions()) != 0 {
		t.Fatalf("AppArmor actions = %#v, want none", tools.apparmor.Actions())
	}
	if tools.udev.Reloads() != 1 || tools.udev.Settles() != 1 || !tools.modules.Loaded()["vhost_vsock"] {
		t.Fatalf("later host effects = udev reloads %d, settles %d, modules %#v", tools.udev.Reloads(), tools.udev.Settles(), tools.modules.Loaded())
	}
	if !strings.Contains(stdout.String(), "AppArmor profile: not required (ABI 4.0 unavailable)") {
		t.Fatalf("setup output = %q", stdout.String())
	}
}

func TestProductionSetupDetectsAppArmorFourAfterInstallingDependencies(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	abiPath := filepath.Join(root, "etc/apparmor.d/abi/4.0")
	if err := os.Remove(abiPath); err != nil {
		t.Fatal(err)
	}
	restrictionPath := filepath.Join(root, "proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err := os.MkdirAll(filepath.Dir(restrictionPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restrictionPath, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manager.Apt = aptOperationClient{installEffect: func() error {
		return os.WriteFile(abiPath, []byte("installed AppArmor ABI 4.0"), 0o644)
	}}

	if err := manager.Setup(t.Context(), SetupOptions{Apply: true}); err != nil {
		t.Fatal(err)
	}

	profilePath := filepath.Join(root, "etc/apparmor.d/usr.local.bin.vm")
	if !tools.apparmor.Loaded()[profilePath] {
		t.Fatalf("loaded AppArmor profiles = %#v", tools.apparmor.Loaded())
	}
	profile, err := os.ReadFile(profilePath)
	if err != nil || !strings.Contains(string(profile), "abi <abi/4.0>,") || !strings.Contains(string(profile), "  userns,") {
		t.Fatalf("AppArmor profile = %q, %v", profile, err)
	}
}

func TestProductionSetupRejectsEnabledRestrictionWithoutAppArmorFour(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	if err := os.Remove(filepath.Join(root, "etc/apparmor.d/abi/4.0")); err != nil {
		t.Fatal(err)
	}
	restrictionPath := filepath.Join(root, "proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err := os.MkdirAll(filepath.Dir(restrictionPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restrictionPath, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true})

	want := "AppArmor user namespace policy is unavailable\n" +
		"  expected path: /etc/apparmor.d/abi/4.0\n" +
		"  user namespace restriction: enabled\n" +
		"  hint: reinstall the apparmor package, then retry host setup"
	if !errors.Is(err, os.ErrNotExist) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
	if len(tools.apparmor.Actions()) != 0 || tools.udev.Reloads() != 0 || len(tools.modules.Actions()) != 0 {
		t.Fatalf("host effects = AppArmor %#v, udev %d, modules %#v", tools.apparmor.Actions(), tools.udev.Reloads(), tools.modules.Actions())
	}
}

func TestSetupReportsAppArmorABIInspectionFailure(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("AppArmor policy directory is unreadable")
	manager.Stat = func(path string) (os.FileInfo, error) {
		if strings.HasSuffix(path, "/etc/apparmor.d/abi/4.0") {
			return nil, cause
		}
		return os.Stat(path)
	}

	err := manager.Setup(t.Context(), SetupOptions{})

	want := "AppArmor policy ABI could not be inspected\n" +
		"  expected path: /etc/apparmor.d/abi/4.0\n" +
		"  reason: filesystem operation failed\n" +
		"  hint: inspect the path ownership and permissions before retrying"
	if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsInvalidAppArmorRestriction(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	if err := os.Remove(filepath.Join(root, "etc/apparmor.d/abi/4.0")); err != nil {
		t.Fatal(err)
	}
	restrictionPath := filepath.Join(root, "proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err := os.MkdirAll(filepath.Dir(restrictionPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restrictionPath, []byte("unexpected\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := manager.Setup(t.Context(), SetupOptions{})

	want := "AppArmor user namespace restriction is invalid\n" +
		"  expected path: /proc/sys/kernel/apparmor_restrict_unprivileged_userns\n" +
		"  expected value: 0 or 1\n" +
		"  system error: unexpected restriction value \"unexpected\""
	if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsStaleAppArmorProfileCleanupFailure(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	if err := os.Remove(filepath.Join(root, "etc/apparmor.d/abi/4.0")); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(root, "etc/apparmor.d/usr.local.bin.vm")
	if err := os.MkdirAll(filepath.Join(profilePath, "unexpected-child"), 0o755); err != nil {
		t.Fatal(err)
	}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true})

	want := "obsolete AppArmor profile could not be removed\n" +
		"  expected path: /etc/apparmor.d/usr.local.bin.vm\n" +
		"  reason: filesystem operation failed\n" +
		"  hint: inspect the path ownership and permissions before retrying"
	if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsAppArmorInstallationRemediation(t *testing.T) {
	tests := []struct {
		name     string
		sentinel error
		summary  string
		hint     string
	}{
		{
			name: "not found", sentinel: toolapparmor.ErrExecutableNotFound,
			summary: "AppArmor profile loader is unavailable",
			hint:    "install the apparmor package, which provides apparmor_parser, and retry",
		},
		{
			name: "invalid installation", sentinel: toolapparmor.ErrInvalidInstallation,
			summary: "AppArmor profile loader installation is invalid",
			hint:    "reinstall the apparmor package, which provides apparmor_parser, and retry",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			manager.AppArmor = appArmorAvailabilityClient{err: test.sentinel}

			err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

			want := test.summary + "\n" +
				"  expected executable: apparmor_parser\n" +
				"  hint: " + test.hint
			if !errors.Is(err, test.sentinel) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Setup() error = %q, want %q", err, want)
			}
		})
	}
}

func TestSetupReportsAppArmorAvailabilityResourceFailures(t *testing.T) {
	tests := []struct {
		name     string
		sentinel error
		cause    error
		summary  string
	}{
		{
			name: "resource exhausted", sentinel: toolapparmor.ErrResourceExhausted,
			cause: errors.New("too many open files"), summary: "the host is temporarily out of resources",
		},
		{
			name: "local resource", sentinel: toolapparmor.ErrLocalResource,
			cause: errors.New("input/output error"), summary: "a local host resource failed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationAvailable, Sentinel: test.sentinel, Cause: test.cause}
			manager.AppArmor = appArmorAvailabilityClient{err: clientErr}

			err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

			want := test.summary + "\n" +
				"  stage: locate apparmor_parser\n" +
				"  system error: apparmor.available: " + test.cause.Error()
			if !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Setup() error = %q, want %q", err, want)
			}
		})
	}
}

func TestSetupReportsUnexpectedAppArmorLookupFailureAsDeveloperBug(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("invalid lookup state")
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationAvailable, Sentinel: toolapparmor.ErrFailure, Cause: cause}
	manager.AppArmor = appArmorAvailabilityClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this is a VM bug\n" +
		"  stage: locate apparmor_parser\n" +
		"  system error: apparmor.available: invalid lookup state\n" +
		"  hint: send this error and debug output to the VM developers"
	if !errors.Is(err, toolapparmor.ErrFailure) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeInternal) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsAppArmorReloadInstallationRemediation(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("apparmor_parser disappeared")
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Started: true, Sentinel: toolapparmor.ErrInvalidInstallation, Cause: cause}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "AppArmor profile loader installation is invalid\n" +
		"  expected executable: apparmor_parser\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  hint: reinstall the apparmor package, which provides apparmor_parser, and retry"
	if !errors.Is(err, toolapparmor.ErrInvalidInstallation) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsAppArmorReloadContextFailureByExecutionStage(t *testing.T) {
	tests := []struct {
		name    string
		started bool
		cause   error
		code    diagnostic.Code
		summary string
		hint    string
	}{
		{
			name: "timeout before start", cause: context.DeadlineExceeded, code: diagnostic.CodeTimeout,
			summary: "AppArmor profile reload timed out before it started", hint: "try the same host setup command again",
		},
		{
			name: "canceled after start", started: true, cause: context.Canceled, code: diagnostic.CodeUnavailable,
			summary: "AppArmor profile reload was canceled after it started", hint: "rerun the same host setup command to complete the AppArmor changes",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Started: test.started, Sentinel: toolapparmor.ErrContextCanceled, Cause: test.cause}
			manager.AppArmor = appArmorReloadClient{err: clientErr}

			err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

			want := test.summary + "\n" +
				"  profile: vm-dev\n" +
				"  stage: reload AppArmor policy\n" +
				"  hint: " + test.hint
			if !errors.Is(err, toolapparmor.ErrContextCanceled) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, test.code) || err.Error() != want {
				t.Fatalf("Setup() error = %q, want %q", err, want)
			}
		})
	}
}

func TestSetupReportsAppArmorReloadResourceFailures(t *testing.T) {
	tests := []struct {
		name     string
		sentinel error
		cause    error
		summary  string
	}{
		{
			name: "resource exhausted", sentinel: toolapparmor.ErrResourceExhausted,
			cause: errors.New("too many open files"), summary: "the host is temporarily out of resources",
		},
		{
			name: "local resource", sentinel: toolapparmor.ErrLocalResource,
			cause: errors.New("input/output error"), summary: "a local host resource failed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, t.TempDir(), &stdout)
			clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Sentinel: test.sentinel, Cause: test.cause}
			manager.AppArmor = appArmorReloadClient{err: clientErr}

			err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

			want := test.summary + "\n" +
				"  profile: vm-dev\n" +
				"  stage: reload AppArmor policy\n" +
				"  system error: apparmor.reload: " + test.cause.Error()
			if !errors.Is(err, test.sentinel) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Setup() error = %q, want %q", err, want)
			}
		})
	}
}

func TestSetupAdvisesRetryForBusyAppArmorExecutable(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("text file busy")
	clientErr := &toolapparmor.Error{
		Operation: toolapparmor.OperationReload, Sentinel: toolapparmor.ErrLocalResource,
		Traits: []error{toolapparmor.ErrRetry}, Reason: "the apparmor_parser executable is temporarily busy", Cause: cause,
	}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "a local host resource failed\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  reason: the apparmor_parser executable is temporarily busy\n" +
		"  hint: retry the same host setup command"
	if !errors.Is(err, toolapparmor.ErrLocalResource) || !errors.Is(err, toolapparmor.ErrRetry) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsRetryableAppArmorSignalWithReason(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("signal: terminated")
	clientErr := &toolapparmor.Error{
		Operation: toolapparmor.OperationReload, Started: true, Sentinel: toolapparmor.ErrRetry,
		Reason: "the apparmor_parser process ended with signal: terminated", Cause: cause,
	}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "AppArmor profile reload was interrupted\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  reason: the apparmor_parser process ended with signal: terminated\n" +
		"  hint: retry the same host setup command"
	if !errors.Is(err, toolapparmor.ErrRetry) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsHostRootRequirementForAppArmorDenial(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("AppArmor parser error: Operation not permitted")
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Sentinel: toolapparmor.ErrPermissionDenied, Cause: cause}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "AppArmor profile could not be loaded\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  hint: run host setup as host root outside a restricted container or user namespace"
	if !errors.Is(err, toolapparmor.ErrPermissionDenied) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodePermission) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsUnsupportedHostForUnsupportedAppArmor(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("AppArmor parser error: Operation not supported")
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Sentinel: toolapparmor.ErrOperationNotSupported, Cause: cause}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this host OS isn't supported\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  system error: apparmor.reload: " + cause.Error()
	if !errors.Is(err, toolapparmor.ErrOperationNotSupported) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsInternalAppArmorFailureAsDeveloperBug(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("generated profile has a syntax error")
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Sentinel: toolapparmor.ErrFailure, Cause: cause}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this is a VM bug\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  hint: set VM_SUBCOMMAND_DEBUG_DIR to an owner-only 0700 directory, reproduce the failure, and send the resulting debug log to the VM developers"
	if !errors.Is(err, toolapparmor.ErrFailure) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeInternal) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsInternalAppArmorFailureWithDebugLog(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	logPath := filepath.Join(".state", "debug", "apparmor-failure.log")
	cause := &subprocess.Failure{Err: errors.New("generated profile has a syntax error"), LogPath: logPath}
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Sentinel: toolapparmor.ErrFailure, Cause: cause}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this is a VM bug\n" +
		"  profile: vm-dev\n" +
		"  stage: reload AppArmor policy\n" +
		"  debug log: " + logPath + "\n" +
		"  hint: send the attached debug log to the VM developers"
	if !errors.Is(err, toolapparmor.ErrFailure) || !diagnostic.IsCode(err, diagnostic.CodeInternal) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupWarnsAndContinuesAfterInformationalAppArmorFailure(t *testing.T) {
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, t.TempDir(), &stdout)
	stderr := manager.Stderr.(*bytes.Buffer)
	cause := errors.New("output stream closed")
	clientErr := &toolapparmor.Error{Operation: toolapparmor.OperationReload, Started: true, Sentinel: toolapparmor.ErrInformational, Cause: cause}
	manager.AppArmor = appArmorReloadClient{err: clientErr}

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	wantWarning := "warning: AppArmor profile was loaded, but subprocess reporting failed\n" +
		"  apparmor.reload: output stream closed\n"
	if err != nil || stderr.String() != wantWarning || !strings.Contains(stdout.String(), "Host setup complete") || tools.udev.Reloads() != 1 {
		t.Fatalf("Setup() error = %v, stderr = %q, stdout = %q, udev reloads = %d", err, stderr.String(), stdout.String(), tools.udev.Reloads())
	}
}

func TestSetupReportsACLExecutableRemediation(t *testing.T) {
	tests := []struct {
		name     string
		sentinel error
		hint     string
	}{
		{name: "not found", sentinel: toolacl.ErrExecutableNotFound, hint: "install the acl package, which provides setfacl, and retry"},
		{name: "invalid installation", sentinel: toolacl.ErrInvalidInstallation, hint: "reinstall the acl package, which provides setfacl, and retry"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			device := filepath.Join(root, "dev/kvm")
			if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(device, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout bytes.Buffer
			manager, tools := testSetupManager(t, root, &stdout)
			tools.acl.AddFault(acldry.Fault{Point: acldry.BeforeEffect, Err: test.sentinel})

			err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

			want := "VM device access could not be granted\n" +
				"  user ID: 1000\n" +
				"  stage: apply device ACLs\n" +
				"  hint: " + test.hint
			if !errors.Is(err, test.sentinel) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("Setup() error = %q, want %q", err, want)
			}
		})
	}
}

func TestSetupReportsACLContextFailureByExecutionStage(t *testing.T) {
	tests := []struct {
		name    string
		started bool
		cause   error
		code    diagnostic.Code
		summary string
		hint    string
	}{
		{
			name: "timeout before start", cause: context.DeadlineExceeded, code: diagnostic.CodeTimeout,
			summary: "device ACL application timed out before it started", hint: "try the same host setup command again",
		},
		{
			name: "canceled after start", started: true, cause: context.Canceled, code: diagnostic.CodeUnavailable,
			summary: "device ACL application was canceled after it started", hint: "rerun the same host setup command to complete the ACL changes",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			device := filepath.Join(root, "dev/kvm")
			if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(device, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout bytes.Buffer
			manager, _ := testSetupManager(t, root, &stdout)
			clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Started: test.started, Sentinel: toolacl.ErrContextCanceled, Cause: test.cause}
			manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

			err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

			want := test.summary + "\n" +
				"  user ID: 1000\n" +
				"  stage: apply device ACLs\n" +
				"  hint: " + test.hint
			if !errors.Is(err, toolacl.ErrContextCanceled) || !errors.Is(err, test.cause) || !diagnostic.IsCode(err, test.code) || err.Error() != want {
				t.Fatalf("Setup() error = %q, want %q", err, want)
			}
		})
	}
}

func TestSetupWarnsAndContinuesAfterInformationalACLFailure(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	stderr := manager.Stderr.(*bytes.Buffer)
	tools.acl.AddFault(acldry.Fault{Point: acldry.AfterEffect, Err: toolacl.ErrInformational})

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	wantWarning := "warning: device ACLs were applied, but subprocess reporting failed\n" +
		"  informational failure\n"
	if err != nil || stderr.String() != wantWarning || !strings.Contains(stdout.String(), "Host setup complete") || len(tools.acl.Grants()) != 1 {
		t.Fatalf("Setup() error = %v, stderr = %q, stdout = %q, grants = %#v", err, stderr.String(), stdout.String(), tools.acl.Grants())
	}
}

func TestSetupRejectsIneffectiveDeviceACL(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/vhost-vsock")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("ACL mask does not allow writes")
	clientErr := &toolacl.Error{Operation: toolacl.OperationVerifyReadWrite, Started: true, Sentinel: toolacl.ErrVerificationFailed, Cause: cause}
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "VM device access could not be verified\n" +
		"  user ID: 1000\n" +
		"  stage: verify device ACLs\n" +
		"  hint: inspect udev device rules and ACL support before retrying"
	if !errors.Is(err, toolacl.ErrVerificationFailed) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsInternalACLFailureWithDebugLog(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	logPath := filepath.Join(".state", "debug", "acl-failure.log")
	cause := &subprocess.Failure{Err: errors.New("argument list too long"), LogPath: logPath}
	clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrFailure, Cause: cause}
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this is a VM bug\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  debug log: " + logPath + "\n" +
		"  hint: send the attached debug log to the VM developers"
	if !errors.Is(err, toolacl.ErrFailure) || !diagnostic.IsCode(err, diagnostic.CodeInternal) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupRequestsDebugLogForInternalACLFailure(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("invalid generated ACL arguments")
	clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrFailure, Cause: cause}
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this is a VM bug\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  hint: set VM_SUBCOMMAND_DEBUG_DIR to an owner-only 0700 directory, reproduce the failure, and send the resulting debug log to the VM developers"
	if !errors.Is(err, toolacl.ErrFailure) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeInternal) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsACLSubprocessExecutionFailure(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("resource temporarily unavailable")
	clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrResourceExhausted, Cause: cause}
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "the host is temporarily out of resources\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  system error: acl.grant-read-write: resource temporarily unavailable"
	if !errors.Is(err, toolacl.ErrResourceExhausted) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsLocalACLResourceFailureWithoutRetry(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("input/output error")
	clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrLocalResource, Cause: cause}
	calls := 0
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { calls++; return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "a local host resource failed\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  system error: acl.grant-read-write: input/output error"
	if !errors.Is(err, toolacl.ErrLocalResource) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want || calls != 1 {
		t.Fatalf("Setup() error = %q, want %q, ACL calls = %d", err, want, calls)
	}
}

func TestSetupAdvisesRetryForRetryableLocalACLResource(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("text file busy")
	clientErr := &toolacl.Error{
		Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrLocalResource,
		Traits: []error{toolacl.ErrRetry}, Reason: "the setfacl executable is temporarily busy", Cause: cause,
	}
	calls := 0
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { calls++; return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "a local host resource failed\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  reason: the setfacl executable is temporarily busy\n" +
		"  hint: retry the same host setup command"
	if !errors.Is(err, toolacl.ErrLocalResource) || !errors.Is(err, toolacl.ErrRetry) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want || calls != 1 {
		t.Fatalf("Setup() error = %q, want %q, ACL calls = %d", err, want, calls)
	}
}

func TestSetupReportsRetryableACLSignalWithReason(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("signal: terminated")
	clientErr := &toolacl.Error{
		Operation: toolacl.OperationGrantReadWrite, Started: true, Sentinel: toolacl.ErrRetry,
		Reason: "the setfacl process ended with signal: terminated", Cause: cause,
	}
	calls := 0
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { calls++; return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "device ACL application was interrupted\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  reason: the setfacl process ended with signal: terminated\n" +
		"  hint: retry the same host setup command"
	if !errors.Is(err, toolacl.ErrRetry) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want || calls != 1 {
		t.Fatalf("Setup() error = %q, want %q, ACL calls = %d", err, want, calls)
	}
}

func TestSetupReportsUnsupportedHostForUnsupportedACLs(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("exit status 1")
	clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrOperationNotSupported, Cause: cause}
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "this host OS isn't supported\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  system error: acl.grant-read-write: exit status 1"
	if !errors.Is(err, toolacl.ErrOperationNotSupported) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupReportsHostRootRequirementForACLDenial(t *testing.T) {
	root := t.TempDir()
	device := filepath.Join(root, "dev/kvm")
	if err := os.MkdirAll(filepath.Dir(device), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	cause := errors.New("exit status 1")
	clientErr := &toolacl.Error{Operation: toolacl.OperationGrantReadWrite, Sentinel: toolacl.ErrPermissionDenied, Cause: cause}
	manager.ACL = aclClientFunc(func(context.Context, int, []string) error { return clientErr })

	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})

	want := "VM device access could not be granted\n" +
		"  user ID: 1000\n" +
		"  stage: apply device ACLs\n" +
		"  hint: run host setup as host root outside a restricted container or user namespace"
	if !errors.Is(err, toolacl.ErrPermissionDenied) || !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodePermission) || err.Error() != want {
		t.Fatalf("Setup() error = %q, want %q", err, want)
	}
}

func TestSetupPreservesAmbiguousAppArmorEffectAndStops(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, tools := testSetupManager(t, root, &stdout)
	tools.apparmor.AddFault(apparmordry.Fault{Point: apparmordry.AfterEffect, Err: errors.New("reload result unavailable")})
	err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true})
	profilePath := filepath.Join(root, "etc/apparmor.d/vm-dev")
	if !errors.Is(err, toolapparmor.ErrFailure) || !tools.apparmor.Loaded()[profilePath] || tools.udev.Reloads() != 0 || len(tools.acl.Grants()) != 0 {
		t.Fatalf("error/effects = %v, AppArmor %#v, udev %d, ACL %#v", err, tools.apparmor.Loaded(), tools.udev.Reloads(), tools.acl.Grants())
	}
}

func TestDevelopmentSetupAuthorizesExactExecutableWithoutInstalling(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, root, &stdout)
	executable, err := manager.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Setup(t.Context(), SetupOptions{Apply: true, Development: true, SkipDeps: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/local/bin/vm")); !os.IsNotExist(err) {
		t.Fatalf("development setup installed production binary: %v", err)
	}
	profile, err := os.ReadFile(filepath.Join(root, "etc/apparmor.d/vm-dev"))
	if err != nil || !strings.Contains(string(profile), fmt.Sprintf(`profile vm-dev "%s"`, executable)) {
		t.Fatalf("development AppArmor profile = %q, %v", profile, err)
	}
}

func TestDependenciesRequireManagedPasstOnEveryUbuntuRelease(t *testing.T) {
	for _, suite := range []string{"jammy", "noble", "resolute"} {
		for _, apply := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/apply=%v", suite, apply), func(t *testing.T) {
				var stdout bytes.Buffer
				root := t.TempDir()
				manager, tools := testSetupManager(t, root, &stdout)
				if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nVERSION_CODENAME="+suite+"\n"), 0644); err != nil {
					t.Fatal(err)
				}
				called := false
				manager.InstallPasst = func(context.Context) error {
					called = true
					for _, name := range []string{"build-essential", "curl", "xz-utils"} {
						if !tools.apt.Installed()[name] {
							t.Fatalf("missing source prerequisite: %s", name)
						}
					}
					if tools.apt.Installed()["passt"] {
						t.Fatal("requested distro passt")
					}
					return nil
				}
				if err := manager.Dependencies(t.Context(), apply, false); err != nil {
					t.Fatal(err)
				}
				if called != apply {
					t.Fatalf("source install called=%v, apply=%v", called, apply)
				}
				if !strings.Contains(stdout.String(), "Passt: pinned source release 2026_01_20.386b5f5 (reuse an installed executable when present)\n") {
					t.Fatalf("missing source-install plan: %s", stdout.String())
				}
				if !apply && len(tools.apt.Actions()) != 0 {
					t.Fatal("dependency plan changed packages")
				}
			})
		}
	}
}

func TestNobleSetupPreservesPasstBuildFailure(t *testing.T) {
	var stdout bytes.Buffer
	manager, _ := testSetupManager(t, t.TempDir(), &stdout)
	cause := errors.New("passt compiler failed")
	manager.InstallPasst = func(context.Context) error { return cause }
	if err := manager.Setup(t.Context(), SetupOptions{Apply: true}); !errors.Is(err, cause) {
		t.Fatalf("setup lost passt build error: %v", err)
	}
	if strings.Contains(stdout.String(), "Host setup complete") {
		t.Fatal("failed source build reported successful setup")
	}
}
