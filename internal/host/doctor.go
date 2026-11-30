// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/gotoolchain"
	"github.com/NVIDIA/vmctl/internal/hostcheck"
	"github.com/NVIDIA/vmctl/internal/nativeqemu"
)

const readWriteAccess = 6 // R_OK | W_OK for access(2).

type Check struct {
	Name     string
	Required bool
	OK       bool
	Detail   string
}

type Inspector struct {
	ManagedQEMU func(context.Context, string) (string, error)
	Commands    hostcheck.Client
	// ManagedGo returns the managed Go toolchain, or "" when none is installed.
	ManagedGo func() (string, error)
	// GoVersion reports a go executable's release, such as go1.26.7.
	GoVersion func(context.Context, string) (string, error)
	Stat      func(string) (os.FileInfo, error)
	ReadFile  func(string) ([]byte, error)
	Access    func(string, uint32) error
	GOOS      string
}

type ReadinessReport struct {
	Checks []Check
	Ready  bool
}

type ReadinessService struct {
	Inspector Inspector
}

func NewReadinessService() ReadinessService {
	return ReadinessService{Inspector: NewInspector()}
}

func (s ReadinessService) Inspect(ctx context.Context) (ReadinessReport, error) {
	if err := ctx.Err(); err != nil {
		return ReadinessReport{}, err
	}
	if s.Inspector.Commands == nil || s.Inspector.Stat == nil {
		return ReadinessReport{}, &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "host readiness inspection is unavailable",
			Fields: []diagnostic.Field{{Label: "problem", Value: "inspector dependencies are incomplete"}},
		}
	}
	checks, err := s.Inspector.Checks(ctx)
	if err != nil {
		return ReadinessReport{}, err
	}
	report := ReadinessReport{Checks: append([]Check(nil), checks...), Ready: Ready(checks)}
	if !report.Ready {
		return report, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "host is not ready",
			Fields: []diagnostic.Field{{Label: "required components", Value: "one or more checks shown above are missing"}},
			Hint:   "install the required components and run 'vm doctor' again",
		}
	}
	return report, nil
}

func NewInspector() Inspector {
	return Inspector{ManagedQEMU: QEMUInspector("", ""), Commands: hostcheck.NewLive(), ManagedGo: gotoolchain.Resolve, GoVersion: godevice.Version, Stat: os.Stat, ReadFile: os.ReadFile, Access: syscall.Access, GOOS: runtime.GOOS}
}

func (i Inspector) Checks(ctx context.Context) ([]Check, error) {
	checks := []Check{{
		Name:     "linux",
		Required: true,
		OK:       i.GOOS == "linux",
		Detail:   fmt.Sprintf("host operating system is %s", i.GOOS),
	}}

	for _, device := range []struct {
		name, path string
		required   bool
	}{{"kvm", "/dev/kvm", false}, {"vsock", "/dev/vhost-vsock", true}} {
		check, err := i.device(device.name, device.path, device.required)
		if err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	commands, err := i.Commands.Inspect()
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host command availability could not be inspected", Cause: err}
	}
	if i.GOOS == "linux" && i.ReadFile != nil {
		check, err := i.swtpmPolicyCheck()
		if err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	for _, command := range commands {
		if (command.Name == "qemu" || command.Name == "qemu-arm64") && i.ManagedQEMU != nil {
			path, err := i.ManagedQEMU(ctx, command.Executable)
			if err != nil {
				return nil, err
			}
			command.Available, command.Path = true, path
		}
		// Device builds prefer the managed toolchain, which is not on PATH.
		if command.Name == "go" && i.ManagedGo != nil {
			managed, err := i.ManagedGo()
			if err != nil {
				return nil, err
			}
			if managed != "" {
				command.Available, command.Path = true, managed
			}
		}
		detail := command.Path
		if !command.Available {
			detail = command.Executable + " not found on PATH"
			if command.Name == "passt" {
				detail = "required managed passt missing: " + command.Executable + "; run 'sudo vm host setup --apply'"
			}
			if command.Name == "swtpm" || command.Name == "swtpm_setup" || command.Name == "swtpm-localca" {
				detail = command.Executable + " not found"
				if len(command.Candidates) == 0 {
					detail += " on PATH"
				}
				detail += "; VMs with tpm need swtpm and swtpm-tools; run 'sudo vm host setup --apply'"
			}
			if command.Name == "go" || command.Name == "cc" {
				detail += "; to build devices, run 'sudo vm host setup --apply --device-builds'"
			}
		}
		if command.Name == "go" {
			// Name the release device builds expect so users can install it.
			expected := "go" + gotoolchain.Version
			detail += "; device builds expect " + expected
			if command.Available && i.GoVersion != nil {
				reported, err := i.GoVersion(ctx, command.Path)
				if err != nil {
					return nil, err
				}
				detail = command.Path + " reports " + reported + "; device builds expect " + expected
			}
		}
		checks = append(checks, Check{Name: command.Name, Required: command.Required, OK: command.Available, Detail: detail})
	}
	return checks, nil
}

func (i Inspector) device(name, path string, required bool) (Check, error) {
	_, err := i.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return Check{Name: name, Required: required, Detail: path + " is unavailable"}, nil
		}
		return Check{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host device could not be inspected", Fields: []diagnostic.Field{{Label: "device", Value: name}, {Label: "expected path", Value: path}}, Cause: err}
	}
	if i.Access != nil {
		if err := i.Access(path, readWriteAccess); err != nil {
			if errors.Is(err, os.ErrPermission) {
				return Check{Name: name, Required: required, Detail: path + " is not readable and writable by this user"}, nil
			}
			return Check{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "host device access could not be inspected", Fields: []diagnostic.Field{{Label: "device", Value: name}, {Label: "expected path", Value: path}}, Cause: err}
		}
	}
	return Check{Name: name, Required: required, OK: true, Detail: path}, nil
}

func Ready(checks []Check) bool {
	for _, check := range checks {
		if check.Required && !check.OK {
			return false
		}
	}
	return true
}

// QEMUInspector checks the directory selected by this request, including its
// inventory, so doctor cannot report a distro emulator as the managed runtime.
func QEMUInspector(directory, expected string) func(context.Context, string) (string, error) {
	return func(ctx context.Context, name string) (string, error) {
		path := directory
		if path == "" {
			path = filepath.Join(nativeqemu.Root, "current")
		}
		if _, err := nativeqemu.ValidateDirectory(ctx, path, expected); err != nil {
			return "", err
		}
		return filepath.Join(path, "bin", name), nil
	}
}
