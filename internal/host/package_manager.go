// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	toolapt "github.com/NVIDIA/vmctl/internal/clients/apt"
	toolrpm "github.com/NVIDIA/vmctl/internal/clients/rpm"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type hostPackageManager struct {
	name string
	apt  toolapt.Client
	rpm  toolrpm.Client
}

func (m *SetupManager) packageManager() (hostPackageManager, error) {
	apt := m.apt()
	aptAvailable, aptErr := apt.Available()
	if aptErr != nil && !diagnostic.IsPrimary(aptErr, toolapt.ErrOperationNotSupported) {
		return hostPackageManager{}, aptAvailabilityError(aptErr)
	}
	// TODO: Add an explicit package-manager override for hosts where executable discovery is ambiguous.
	switch {
	case aptAvailable:
		return hostPackageManager{name: "apt-get", apt: apt}, nil
	}
	dnf := m.dnf()
	dnfAvailable, err := dnf.Available()
	if err != nil {
		return hostPackageManager{}, packageManagerDetectionError("dnf", err)
	}
	switch {
	case dnfAvailable:
		return hostPackageManager{name: "dnf", rpm: dnf}, nil
	}
	yum := m.yum()
	yumAvailable, err := yum.Available()
	if err != nil {
		return hostPackageManager{}, packageManagerDetectionError("yum", err)
	}
	switch {
	case yumAvailable:
		return hostPackageManager{name: "yum", rpm: yum}, nil
	default:
		return hostPackageManager{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "this host OS isn't supported",
			Fields: []diagnostic.Field{{Label: "expected executable", Value: "apt-get, dnf, or yum"}, {Label: "stage", Value: "locate package manager"}},
		}
	}
}

func aptAvailabilityError(err error) error {
	switch {
	case diagnostic.IsPrimary(err, toolapt.ErrOperationNotSupported):
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "this host OS isn't supported", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apt-get"}, {Label: "stage", Value: "locate apt-get"}}, Cause: err}
	case diagnostic.IsPrimary(err, toolapt.ErrResourceExhausted):
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "the host is temporarily out of resources", Fields: []diagnostic.Field{{Label: "stage", Value: "locate apt-get"}}, Cause: err}
	case diagnostic.IsPrimary(err, toolapt.ErrLocalResource):
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "a local host resource failed", Fields: []diagnostic.Field{{Label: "stage", Value: "locate apt-get"}}, Cause: err}
	case diagnostic.IsPrimary(err, toolapt.ErrFailure):
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "this is a VM bug", Fields: []diagnostic.Field{{Label: "stage", Value: "locate apt-get"}, {Label: "system error", Value: err.Error()}}, Hint: "send this error and debug output to the VM developers", Cause: err, CauseSensitive: true}
	default:
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host package manager availability could not be checked", Fields: []diagnostic.Field{{Label: "expected executable", Value: "apt-get"}}, Cause: err}
	}
}

func packageManagerDetectionError(executable string, err error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "host package manager availability could not be checked",
		Fields: []diagnostic.Field{{Label: "expected executable", Value: executable}, {Label: "stage", Value: "locate package manager"}},
		Cause:  err,
	}
}

func (p hostPackageManager) runtimePackages() []string {
	if p.name == "apt-get" {
		return append([]string(nil), RuntimePackages...)
	}
	return []string{
		"qemu-kvm-core", "qemu-img", "ipxe-roms-qemu", "iproute", "openssh-clients", "acl", "util-linux",
		"wireguard-tools", "packer", "gcc", "gcc-c++", "make", "curl", "xz", "swtpm", "swtpm-tools", "usbredir",
	}
}

func (p hostPackageManager) nativePackages() []string {
	if p.name == "apt-get" {
		return append([]string(nil), nativeQEMUPackages...)
	}
	return []string{
		"gcc", "gcc-c++", "make", "bzip2", "meson", "ninja-build", "pkgconf-pkg-config", "python3",
		"python3-pip", "python3-wheel", "python3-setuptools",
		"glib2-devel", "pixman-devel", "zlib-devel", "libfdt-devel", "libslirp-devel", "usbredir-devel", "curl", "xz", "patch",
	}
}

func (p hostPackageManager) buildPackages() []string {
	if p.name == "apt-get" {
		return append([]string(nil), BuildPackages...)
	}
	return []string{"xorriso", "qemu-user-static", "gcc-aarch64-linux-gnu"}
}

func (p hostPackageManager) deviceBuildPackages() []string {
	if p.name == "apt-get" {
		return append([]string(nil), deviceBuildPackages...)
	}
	return []string{"gcc", "gcc-c++", "make"}
}

func (p hostPackageManager) repository() string {
	if p.name == "apt-get" {
		return "https://apt.releases.hashicorp.com"
	}
	return "https://rpm.releases.hashicorp.com/RHEL/hashicorp.repo"
}

func (p hostPackageManager) repositoryName() string { return "hashicorp" }

func (p hostPackageManager) configureRepository(ctx context.Context, manager *SetupManager) error {
	if p.name == "apt-get" {
		repository, err := manager.packerRepository()
		if err != nil {
			return err
		}
		return manager.configurePackerRepository(ctx, repository)
	}
	path := manager.target("/etc/yum.repos.d/hashicorp.repo")
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return hostPathError("HashiCorp package repository state could not be read", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return hostPathError("HashiCorp package repository directory could not be created", filepath.Dir(path), err)
	}
	content := "[hashicorp]\nname=HashiCorp Stable - $basearch\nbaseurl=https://rpm.releases.hashicorp.com/RHEL/$releasever/$basearch/stable\nenabled=1\ngpgcheck=1\ngpgkey=https://rpm.releases.hashicorp.com/gpg\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return hostPathError("HashiCorp package repository could not be configured", path, err)
	}
	return nil
}

func (p hostPackageManager) update(ctx context.Context, manager *SetupManager) error {
	if p.name == "apt-get" {
		return manager.handleAptDependencyError(p.apt.Update(ctx), aptUpdateOperation)
	}
	if err := p.rpm.Update(ctx); err != nil {
		return handleRPMDependencyError(p.name, "update package metadata", err)
	}
	return nil
}

func (p hostPackageManager) install(ctx context.Context, manager *SetupManager, packages []string) error {
	if p.name == "apt-get" {
		return manager.handleAptDependencyError(p.apt.Install(ctx, packages), aptInstallOperation)
	}
	if err := p.rpm.Install(ctx, packages); err != nil {
		return handleRPMDependencyError(p.name, "install required packages", err)
	}
	return nil
}

func handleRPMDependencyError(executable, stage string, err error) error {
	if err == nil {
		return nil
	}
	code := diagnostic.CodeUnavailable
	summary := "host package operation failed"
	hint := "check the package manager output and retry the same host setup command"
	if errors.Is(err, context.Canceled) {
		summary = "host package operation was canceled"
		hint = "retry the same host setup command"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
		summary = "host package operation timed out"
		hint = "retry the same host setup command"
	}
	return &diagnostic.Error{
		Code: code, Summary: summary,
		Fields: []diagnostic.Field{{Label: "package manager", Value: executable}, {Label: "stage", Value: stage}, {Label: "system error", Value: strings.TrimSpace(err.Error())}},
		Hint:   hint, Cause: err,
	}
}

func (m *SetupManager) dnf() toolrpm.Client {
	if m.DNF != nil {
		return m.DNF
	}
	return toolrpm.NewLive("dnf", m.Stdout, m.Stderr)
}

func (m *SetupManager) yum() toolrpm.Client {
	if m.YUM != nil {
		return m.YUM
	}
	return toolrpm.NewLive("yum", m.Stdout, m.Stderr)
}
