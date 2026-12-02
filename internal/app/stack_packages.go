// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"runtime"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/firmwareartifact"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/google/go-containerregistry/pkg/name"
)

type stackPackageSelection struct {
	kind     string
	ref      name.Reference
	arch     string
	machines []string
}

// Plan the entire selection before downloading anything. Device binaries run on
// the host; firmware variants target the guest, which may have a different ISA.
func (s stackApplication) stackPackageSelections(config vmstack.Config, machines []string, all bool) ([]stackPackageSelection, error) {
	groups := map[string]*stackPackageSelection{}
	devices := map[string]bool{}
	if all {
		for device := range config.Devices {
			devices[device] = true
		}
	}
	for _, machine := range machines {
		vm := config.VMs[machine]
		for _, attachment := range vm.Devices {
			devices[attachment.Source] = true
		}
		if vm.FirmwareImage == nil {
			continue
		}
		host := s.config.HostArchitecture
		if host == "" {
			host = runtime.GOARCH
		}
		arch, err := architecture.Resolve(vm.WithBoardDefaults().Arch, host)
		if err != nil {
			return nil, stackPackageFailure(config, "firmware", vm.FirmwareImage.Image, "guest architecture is invalid", err)
		}
		ref, err := ociregistry.ParseReference(vm.FirmwareImage.Image, false)
		if err != nil {
			return nil, stackPackageFailure(config, "firmware", vm.FirmwareImage.Image, "reference is invalid", err)
		}
		key := "firmware:" + ref.Name() + ":" + arch
		if groups[key] == nil {
			groups[key] = &stackPackageSelection{kind: "firmware", ref: ref, arch: arch}
		}
		groups[key].machines = append(groups[key].machines, machine)
	}
	for _, device := range vmstack.SortedKeys(devices) {
		image := config.Devices[device].Image
		// Local source packages are built only by build/up.
		if image == "" {
			continue
		}
		ref, err := ociregistry.ParseReference(image, false)
		if err != nil {
			return nil, stackPackageFailure(config, "device", image, "reference is invalid", err)
		}
		groups["device:"+ref.Name()] = &stackPackageSelection{kind: "device", ref: ref}
	}
	var result []stackPackageSelection
	for _, key := range vmstack.SortedKeys(groups) {
		selection := *groups[key]
		if selection.kind == "device" && (s.config.Devices == nil || s.config.Devices.Packages == nil) || selection.kind == "firmware" && s.config.FirmwarePackages == nil {
			return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack package pull capability is unavailable", Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "asset type", Value: selection.kind}}}
		}
		result = append(result, selection)
	}
	return result, nil
}

func (s stackApplication) pullStackPackages(ctx context.Context, config vmstack.Config, selections []stackPackageSelection, response *StackImageTransferResponse) error {
	for _, selection := range selections {
		transfer := StackPackageTransfer{Kind: selection.kind, Reference: selection.ref.Name(), Architecture: selection.arch}
		if selection.kind == "device" {
			entry, err := s.config.Devices.Packages.Pull(ctx, selection.ref)
			if err != nil {
				return stackPackageFailure(config, selection.kind, selection.ref.Name(), "could not be pulled", err)
			}
			transfer.Digest, transfer.Architecture = entry.Digest, entry.Metadata.Platform.Architecture
			response.Packages = append(response.Packages, transfer)
			continue
		}
		entry, err := s.config.FirmwarePackages.ForArchitecture(selection.arch).Pull(ctx, selection.ref)
		if err != nil {
			return stackPackageFailure(config, selection.kind, selection.ref.Name(), "could not be pulled", err)
		}
		transfer.Digest = entry.Digest
		response.Packages = append(response.Packages, transfer)
		for _, machine := range selection.machines {
			if err := firmwareartifact.CheckRequestedGuest(entry.Metadata, selection.arch, config.VMs[machine].WithBoardDefaults().MachineType); err != nil {
				return stackPackageFailure(config, selection.kind, selection.ref.Name(), "is incompatible with machine "+machine, err)
			}
		}
	}
	return nil
}

func stackPackageFailure(config vmstack.Config, kind, ref, problem string, cause error) error {
	fields := []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "asset type", Value: kind}, {Label: "reference", Value: ref}, {Label: "operation", Value: problem}}
	if primary := diagnostic.Primary(cause); primary != nil {
		result := *primary
		result.Fields = append(fields, primary.Fields...)
		result.Related = append(append([]error(nil), primary.Related...), cause)
		return &result
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack " + kind + " package " + problem, Fields: fields, Cause: cause}
}
