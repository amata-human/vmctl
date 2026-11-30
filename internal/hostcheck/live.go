// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package hostcheck

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/NVIDIA/vmctl/internal/clients/passt"
)

type Live struct {
	lookPath         func(string) (string, error)
	HostArchitecture string
}

var _ Client = (*Live)(nil)

func NewLive() *Live { return &Live{lookPath: exec.LookPath, HostArchitecture: runtime.GOARCH} }

func (c *Live) Inspect() ([]Check, error) {
	lookup := c.lookPath
	if lookup == nil {
		lookup = exec.LookPath
	}
	requirements := requirementsForHost(c.HostArchitecture)
	checks := make([]Check, 0, len(requirements))
	for _, requirement := range requirements {
		path, err := lookupRequirement(lookup, requirement)
		if err != nil && !errors.Is(err, exec.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
			return checks, fmt.Errorf("locate %s: %w", requirement.Executable, err)
		}
		requirement.Available = err == nil
		if err == nil {
			requirement.Path = path
		}
		checks = append(checks, requirement)
	}
	return checks, nil
}

func lookupRequirement(lookup func(string) (string, error), requirement Check) (string, error) {
	if len(requirement.Candidates) == 0 {
		return lookup(requirement.Executable)
	}
	err := error(exec.ErrNotFound)
	for _, candidate := range requirement.Candidates {
		path, candidateErr := lookup(candidate)
		if candidateErr == nil {
			return path, nil
		}
		if !errors.Is(candidateErr, exec.ErrNotFound) && !errors.Is(candidateErr, os.ErrNotExist) {
			err = candidateErr
		}
	}
	return "", err
}

// SwtpmLocalCATools lists where distributions install swtpm_setup's
// certificate tool, which a persistent TPM uses to issue its endorsement-key
// and platform certificates.
var SwtpmLocalCATools = []string{
	"/usr/lib/aarch64-linux-gnu/swtpm/swtpm-localca",
	"/usr/lib/x86_64-linux-gnu/swtpm/swtpm-localca",
	"/usr/bin/swtpm_localca",
}

var baseRequirements = []Check{
	{Name: "qemu", Executable: "qemu-system-x86_64", Required: true},
	{Name: "qemu-arm64", Executable: "qemu-system-aarch64"},
	{Name: "qemu-img", Executable: "qemu-img", Required: true},
	{Name: "ssh", Executable: "ssh", Required: true},
	{Name: "scp", Executable: "scp", Required: true},
	{Name: "ip", Executable: "ip", Required: true},
	{Name: "unshare", Executable: "unshare", Required: true},
	{Name: "nsenter", Executable: "nsenter", Required: true},
	{Name: "systemctl", Executable: "systemctl", Required: true},
	{Name: "systemd-run", Executable: "systemd-run", Required: true},
	{Name: "passt", Executable: passt.Executable, Required: true},
	{Name: "wireguard", Executable: "wg", Required: true},
	{Name: "packer", Executable: "packer", Required: true},
	// Host setup installs swtpm and swtpm-tools for VMs that declare tpm: the
	// emulator, the TPM manufacturing tool and its certificate tool.
	{Name: "swtpm", Executable: "swtpm", Required: true},
	{Name: "swtpm_setup", Executable: "swtpm_setup", Required: true},
	{Name: "swtpm-localca", Executable: "swtpm-localca", Candidates: SwtpmLocalCATools, Required: true},
	// Building native devices from source; published device packages need neither.
	{Name: "cc", Executable: "cc"},
	{Name: "go", Executable: "go"},
}

func requirementsForHost(hostArchitecture string) []Check {
	requirements := append([]Check(nil), baseRequirements...)
	switch hostArchitecture {
	case "aarch", "aarch64", "arm64":
		requirements[0].Required = false
		requirements[1].Required = true
	}
	return requirements
}
