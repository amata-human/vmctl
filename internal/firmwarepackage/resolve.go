// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package firmwarepackage

import (
	"context"
	"errors"
	"os"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
)

// ForArchitecture returns an independent view sharing the durable package cache.
func (s *Service) ForArchitecture(arch string) *Service {
	copy := *s
	copy.Platform = firmwareartifact.Platform{OS: "unknown", Architecture: firmwareartifact.OCIArchitecture(arch)}
	return &copy
}

// Prepare honors a saved machine pin even when the registry tag has moved.
func (s *Service) Prepare(ctx context.Context, reference, digest, architecture, machine string) (firmwareartifact.Entry, error) {
	return s.prepare(ctx, reference, digest, architecture, machine, false)
}

// PrepareRequested caches build inputs before a local runtime is selected.
// Exact machine compatibility is enforced by Prepare after platform resolution.
func (s *Service) PrepareRequested(ctx context.Context, reference, digest, architecture, machine string) (firmwareartifact.Entry, error) {
	return s.prepare(ctx, reference, digest, architecture, machine, true)
}

func (s *Service) prepare(ctx context.Context, reference, digest, architecture, machine string, requested bool) (firmwareartifact.Entry, error) {
	if s == nil {
		return firmwareartifact.Entry{}, localError("firmware package management is unavailable", "", nil)
	}
	ref, err := ociregistry.ParseReference(reference, false)
	if err != nil {
		return firmwareartifact.Entry{}, firmwareartifact.Invalid("firmware registry reference is invalid", err)
	}
	selected := s.ForArchitecture(architecture)
	target := ref.Name()
	if digest != "" {
		if !firmwareartifact.ValidDigest(digest) {
			return firmwareartifact.Entry{}, firmwareartifact.Invalid("saved firmware package digest is invalid", nil)
		}
		target = digest
		ref = ref.Context().Digest(digest)
	}
	entry, err := selected.Resolve(ctx, target)
	if errors.Is(err, identifier.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		entry, err = selected.Pull(ctx, ref)
	}
	if err != nil {
		return firmwareartifact.Entry{}, err
	}
	check := firmwareartifact.CheckGuest
	if requested {
		check = firmwareartifact.CheckRequestedGuest
	}
	if err := check(entry.Metadata, architecture, machine); err != nil {
		return firmwareartifact.Entry{}, err
	}
	return entry, nil
}

func (s *Service) CheckMachine(ctx context.Context, machine domain.Machine) error {
	if machine.FirmwareImage == "" {
		return nil
	}
	if machine.FirmwareDigest == "" {
		return firmwareartifact.Invalid("saved firmware package digest is missing", nil)
	}
	entry, err := s.Prepare(ctx, machine.FirmwareImage, machine.FirmwareDigest, machine.Arch, machine.MachineType)
	if err != nil {
		return err
	}
	if entry.FirmwarePath != machine.Firmware {
		return firmwareartifact.Invalid("saved firmware path does not match its package", nil)
	}
	return nil
}
