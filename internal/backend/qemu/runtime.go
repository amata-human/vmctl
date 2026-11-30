// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"context"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/nativeqemu"
	"path/filepath"
)

func (b *Backend) selectRuntime(ctx context.Context, saved *domain.QEMURuntime) (*domain.QEMURuntime, error) {
	if b.resolveRuntime != nil {
		return b.resolveRuntime(ctx, saved)
	}
	directory, expected := b.Config.QEMURuntimePath, b.Config.QEMURuntimeBuildID
	if saved != nil {
		directory, expected = saved.Directory, saved.BuildID
	}
	if directory == "" {
		directory = filepath.Join(nativeqemu.Root, "current")
	}
	m, err := nativeqemu.ValidateDirectory(ctx, directory, expected)
	if err != nil {
		return nil, err
	}
	if saved != nil && saved.Version != m.Version {
		return nil, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "prepared QEMU runtime version changed", Fields: []diagnostic.Field{{Label: "build ID", Value: saved.BuildID}, {Label: "expected version", Value: saved.Version}, {Label: "actual version", Value: m.Version}}}
	}
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	identity := &domain.QEMURuntime{Directory: directory, BuildID: m.BuildID, Version: m.Version}
	if saved != nil {
		identity.MachineType = saved.MachineType
	}
	return identity, nil
}

// ResolvePlatform binds intent to one immutable runtime before resource creation.
func (b *Backend) ResolvePlatform(ctx context.Context, requested domain.RequestedPlatform, saved *domain.QEMURuntime) (domain.ResolvedPlatform, error) {
	selected, err := b.selectRuntime(ctx, saved)
	if err != nil {
		return domain.ResolvedPlatform{}, err
	}
	client, ok := b.tool().(*toolqemu.Live)
	if !ok {
		return domain.ResolvedPlatform{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "guest platform resolution is unavailable"}
	}
	machine, err := client.ResolveMachineType(ctx, requested.Architecture, requested.MachineType(), selected.Directory)
	if err != nil {
		return domain.ResolvedPlatform{}, err
	}
	selected.MachineType = machine
	return domain.ResolvedPlatform{Requested: requested, Machine: machine, Runtime: *selected}, nil
}

// PinMachine consumes a preflight identity when present. Otherwise it resolves
// a direct machine-create request through the same platform resolver.
func (b *Backend) PinMachine(ctx context.Context, machine domain.Machine) (domain.Machine, error) {
	if _, ok := b.tool().(*toolqemu.Live); !ok {
		return machine, nil
	}
	if machine.QEMU != nil && machine.QEMU.MachineType == machine.MachineType && machine.MachineType != "" {
		selected, err := b.selectRuntime(ctx, machine.QEMU)
		if err != nil {
			return machine, err
		}
		machine.QEMU = selected
		return machine, nil
	}
	requested, err := domain.ParseRequestedPlatform(machine.Arch, machine.MachineType)
	if err != nil {
		return machine, err
	}
	resolved, err := b.ResolvePlatform(ctx, requested, machine.QEMU)
	if err != nil {
		return machine, err
	}
	machine.MachineType, machine.QEMU = resolved.Machine, &resolved.Runtime
	return machine, nil
}

func (b *Backend) SelectRestoreRuntime(ctx context.Context, machine domain.Machine, version, buildID string, legacy bool) (domain.Machine, error) {
	var selected *domain.QEMURuntime
	var err error
	if legacy && buildID == "" && len(machine.Devices) == 0 {
		selected, err = b.selectRuntime(ctx, nil)
	} else {
		if b.Config.QEMURuntimePath != "" && (buildID == "" || buildID == b.Config.QEMURuntimeBuildID) {
			configured, err := b.selectRuntime(ctx, nil)
			if err != nil {
				return machine, err
			}
			if configured.Version == version {
				return restoredPlatform(machine, configured)
			}
		}
		var path string
		var m nativeqemu.Manifest
		path, m, err = nativeqemu.Find(ctx, "", buildID, version)
		selected = &domain.QEMURuntime{Directory: path, BuildID: m.BuildID, Version: m.Version}
	}
	if err != nil {
		return machine, err
	}
	return restoredPlatform(machine, selected)
}

// A restore consumes captured concrete hardware. Family matching is exclusively
// a package/configuration policy and cannot authorize substituting an ABI.
func restoredPlatform(machine domain.Machine, selected *domain.QEMURuntime) (domain.Machine, error) {
	captured := machine.QEMU
	if machine.Runtime != nil && machine.Runtime.QEMU != nil {
		captured = machine.Runtime.QEMU
	}
	if captured != nil && captured.MachineType != "" {
		requested, err := domain.ParseRequestedPlatform(machine.Arch, machine.MachineType)
		if err != nil {
			return machine, err
		}
		expected := domain.ResolvedPlatform{Requested: requested, Machine: captured.MachineType, Runtime: *captured}
		actual := domain.ResolvedPlatform{Requested: requested, Machine: machine.MachineType, Runtime: *selected}
		if !expected.SameIdentity(actual) {
			return machine, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "restore requires the captured guest platform", Fields: []diagnostic.Field{
				{Label: "captured machine", Value: captured.MachineType}, {Label: "requested machine", Value: machine.MachineType},
				{Label: "captured QEMU version", Value: captured.Version}, {Label: "selected QEMU version", Value: selected.Version},
				{Label: "captured build ID", Value: captured.BuildID}, {Label: "selected build ID", Value: selected.BuildID},
			}}
		}
	}
	identity := *selected
	identity.MachineType = machine.MachineType
	machine.QEMU = &identity
	return machine, nil
}
