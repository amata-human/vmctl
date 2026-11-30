// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"runtime"
	"slices"
	"strings"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type QEMUVersionReader func(context.Context, string) (string, error)

// QEMUVersionWarnings compares the selected emulator with each attached image's
// immutable package metadata. Matching versions and source builds stay quiet.
func (s Service) QEMUVersionWarnings(ctx context.Context, machine domain.Machine, readVersion QEMUVersionReader) ([]*diagnostic.Error, error) {
	var warnings []*diagnostic.Error
	var actual string
	seen := make(map[string]bool)
	for _, binding := range machine.Devices {
		if binding.Descriptor.Ports[binding.Port].Chip || seen[binding.DeviceID] {
			continue
		}
		seen[binding.DeviceID] = true
		d, err := s.Resolve(ctx, binding.DeviceID)
		if err != nil {
			return nil, err
		}
		if d.Image == "" {
			continue
		}
		if s.Packages == nil {
			return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device package management is unavailable"}
		}
		entry, err := s.Packages.Resolve(ctx, d.ImageDigest)
		if err != nil {
			return nil, err
		}
		if err := checkImageGuest(entry.Metadata, machine); err != nil {
			return nil, err
		}
		if actual == "" {
			if readVersion == nil {
				return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU version inspection is unavailable"}
			}
			actual, err = readVersion(ctx, machine.Arch)
			if err != nil {
				return nil, err
			}
		}
		if !slices.Contains(entry.Metadata.Runtime.QEMU, actual) {
			warnings = append(warnings, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "device image QEMU version does not match",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "device", Value: d.Name}, {Label: "image digest", Value: d.ImageDigest}, {Label: "required QEMU versions", Value: strings.Join(entry.Metadata.Runtime.QEMU, ", ")}, {Label: "selected QEMU version", Value: actual}},
				Hint:   "use a QEMU version listed by the device image, with the vmctl-pci frontend",
			})
		}
	}
	return warnings, nil
}

func checkImageGuest(metadata deviceartifact.Metadata, machine domain.Machine) error {
	isa, err := architecture.Resolve(machine.Arch, runtime.GOARCH)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device guest architecture is unsupported", Cause: err}
	}
	return deviceartifact.CheckGuest(metadata, isa, machine.MachineType)
}

// CheckImageGuest validates the candidate package against a planned consumer,
// before stack reconciliation stops any existing guests.
func (s Service) CheckImageGuest(ctx context.Context, d domain.VirtualDevice, machine domain.Machine) error {
	if d.ImageDigest == "" {
		return nil
	}
	if s.Packages == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device package management is unavailable"}
	}
	entry, err := s.Packages.Resolve(ctx, d.ImageDigest)
	if err != nil {
		return err
	}
	return checkImageGuest(entry.Metadata, machine)
}
