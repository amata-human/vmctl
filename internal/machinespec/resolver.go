// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	vmprobe "github.com/NVIDIA/vmctl/internal/probe"
)

var ErrInvalidResources = errors.New("invalid machine resources")

func Resolve(input Input) (ResolvedMachineSpec, error) {
	intentSource := input.Source
	if intentSource == "" {
		intentSource = SourceCommand
	}
	overrideSource := input.Overrides.Source
	if overrideSource == "" {
		overrideSource = intentSource
	}
	imageSource := input.ImageSource
	if imageSource == "" {
		imageSource = intentSource
	}
	hostArchitecture := input.HostArchitecture
	if hostArchitecture == "" {
		hostArchitecture = architecture.X86_64
	}
	resolvedArchitecture, err := architecture.Resolve(input.Overrides.Arch, hostArchitecture)
	if err != nil {
		received := input.Overrides.Arch
		if received == "" || strings.EqualFold(strings.TrimSpace(received), "host") {
			received = hostArchitecture
		}
		return ResolvedMachineSpec{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine architecture is not supported",
			Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}, {Label: "received architecture", Value: received}, {Label: "supported architectures", Value: "host, x86_64, aarch64"}},
			Cause:  err,
		}
	}
	resolved := ResolvedMachineSpec{
		ID: input.ID, Name: input.Name, Stack: input.Stack,
		Arch: resolvedArchitecture, CPUs: 2, MemoryMiB: 2048, VsockCID: input.VsockCID, SSHUser: "vm",
		NICs:         append([]domain.MachineNIC(nil), input.NICs...),
		Publications: append([]domain.PortPublication(nil), input.Publications...),
		Provenance: Provenance{
			Fields: map[Field]Source{
				FieldIdentity: intentSource, FieldStack: intentSource,
				FieldImage: SourcePlatform,
				FieldArch:  SourcePlatform, FieldMachineType: SourcePlatform,
				FieldCPUModel: SourcePlatform, FieldSMBIOSManufacturer: SourcePlatform, FieldSMBIOSProduct: SourcePlatform, FieldSMBIOSSerial: SourcePlatform, FieldCPUs: SourcePlatform,
				FieldHugetlbBacked: SourcePlatform, FieldMemoryMerge: SourcePlatform, FieldTPM: SourcePlatform, FieldMemory: SourcePlatform, FieldNICModel: SourcePlatform, FieldDiskController: SourcePlatform,
				FieldFirmware: SourcePlatform, FieldNetbootProtocols: SourcePlatform, FieldBootOrder: SourcePlatform, FieldNICs: intentSource,
				FieldAllowEgress: SourcePlatform, FieldPublications: intentSource,
				FieldEnvironment: SourcePlatform, FieldBootOnceNetwork: SourcePlatform,
				FieldVsockCID: intentSource, FieldSSHUser: SourcePlatform,
				FieldProbes: SourcePlatform,
			},
			Environment: make(map[string]Source),
		},
	}
	if input.Stack == "" {
		resolved.Provenance.Fields[FieldStack] = SourcePlatform
	}
	if input.Image != nil {
		image := input.Image
		resolved.Image = ImageIdentity{ID: image.ID, Tag: image.Tag, Hash: image.Hash}
		resolved.CPUs = image.CPUs
		resolved.MemoryMiB = image.MemoryMiB
		resolved.BootOnceNetwork = image.BootOnceNetwork
		resolved.SSHUser = image.SSHUser
		resolved.ImageProbes = cloneRegistration(image.Probes)
		for _, field := range []Field{FieldCPUs, FieldMemory, FieldBootOnceNetwork, FieldSSHUser, FieldProbes} {
			resolved.Provenance.Fields[field] = SourceImage
		}
		if image.CPUModel != "" {
			resolved.CPUModel = image.CPUModel
			resolved.Provenance.Fields[FieldCPUModel] = SourceImage
		}
		resolved.Provenance.Fields[FieldImage] = imageSource
	}
	if input.Overrides.Arch != "" {
		resolved.Provenance.Fields[FieldArch] = overrideSource
	}
	if input.Image != nil && input.Image.Arch != "" {
		imageArchitecture, imageArchErr := architecture.Canonical(input.Image.Arch)
		if imageArchErr != nil {
			return ResolvedMachineSpec{}, &diagnostic.Error{
				Code: diagnostic.CodeCorrupt, Summary: "image architecture is not supported",
				Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}, {Label: "image", Value: input.Image.Tag}, {Label: "received architecture", Value: input.Image.Arch}, {Label: "supported architectures", Value: "x86_64, aarch64"}},
				Cause:  imageArchErr,
			}
		}
		if imageArchitecture != resolved.Arch {
			return ResolvedMachineSpec{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "machine architecture does not match its image",
				Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}, {Label: "selected architecture", Value: resolved.Arch}, {Label: "image", Value: input.Image.Tag}, {Label: "image architecture", Value: imageArchitecture}},
				Hint:   fmt.Sprintf("select %s for this machine or use an image built for %s", imageArchitecture, resolved.Arch),
			}
		}
	}
	if input.Overrides.Firmware != "" {
		resolved.Firmware = input.Overrides.Firmware
		resolved.Provenance.Fields[FieldFirmware] = overrideSource
	}
	resolved.BoardType = input.Overrides.BoardType
	if input.Overrides.MachineType != "" {
		resolved.MachineType = input.Overrides.MachineType
		resolved.Provenance.Fields[FieldMachineType] = overrideSource
	}
	if input.Overrides.CPUModel != "" {
		resolved.CPUModel = input.Overrides.CPUModel
		resolved.Provenance.Fields[FieldCPUModel] = overrideSource
	}
	if input.Overrides.SMBIOSManufacturer != "" {
		if strings.ContainsAny(input.Overrides.SMBIOSManufacturer, ",\r\n") {
			return ResolvedMachineSpec{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "SMBIOS manufacturer is invalid",
				Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}, {Label: "received manufacturer", Value: input.Overrides.SMBIOSManufacturer}},
				Hint:   "use a single SMBIOS manufacturer string without commas or newlines",
			}
		}
		resolved.SMBIOSManufacturer = input.Overrides.SMBIOSManufacturer
		resolved.Provenance.Fields[FieldSMBIOSManufacturer] = overrideSource
	}
	if input.Overrides.SMBIOSProduct != "" {
		if strings.ContainsAny(input.Overrides.SMBIOSProduct, ",\r\n") {
			return ResolvedMachineSpec{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "SMBIOS product is invalid",
				Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}, {Label: "received product", Value: input.Overrides.SMBIOSProduct}},
				Hint:   "use a single SMBIOS product string without commas or newlines",
			}
		}
		resolved.SMBIOSProduct = input.Overrides.SMBIOSProduct
		resolved.Provenance.Fields[FieldSMBIOSProduct] = overrideSource
	}
	if input.Overrides.SMBIOSSerial != "" {
		if strings.ContainsAny(input.Overrides.SMBIOSSerial, ",\r\n") {
			return ResolvedMachineSpec{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "SMBIOS serial is invalid",
				Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}, {Label: "received serial", Value: input.Overrides.SMBIOSSerial}},
				Hint:   "use a single SMBIOS serial string without commas or newlines",
			}
		}
		resolved.SMBIOSSerial = input.Overrides.SMBIOSSerial
		resolved.Provenance.Fields[FieldSMBIOSSerial] = overrideSource
	}
	if err := domain.ValidateDiskController(input.Name, "primary disk", input.Overrides.Disk.Controller); err != nil {
		return ResolvedMachineSpec{}, err
	}
	resolved.Disk.Controller = input.Overrides.Disk.Controller
	if resolved.Disk.Controller != "" {
		resolved.Provenance.Fields[FieldDiskController] = overrideSource
	}
	if input.Overrides.NICModel != "" {
		resolved.NICModel = input.Overrides.NICModel
		resolved.Provenance.Fields[FieldNICModel] = overrideSource
	}
	if err := domain.ValidateBootOrder(input.Name, input.Overrides.BootOrder); err != nil {
		return ResolvedMachineSpec{}, err
	}
	resolved.BootOrder = append([]string(nil), input.Overrides.BootOrder...)
	if input.Overrides.BootOrder != nil {
		resolved.Provenance.Fields[FieldBootOrder] = overrideSource
	}
	// PXE and HTTP together are the firmware default, so they resolve (and are
	// stored) as unset.
	if protocols := domain.CanonicalNetbootProtocols(input.Overrides.NetbootProtocols); protocols != nil {
		resolved.NetbootProtocols = protocols
		resolved.Provenance.Fields[FieldNetbootProtocols] = overrideSource
	}
	if input.Overrides.CPUs != 0 {
		resolved.CPUs = input.Overrides.CPUs
		resolved.Provenance.Fields[FieldCPUs] = overrideSource
	}
	resolved.HugetlbBacked = input.Overrides.HugetlbBacked
	if input.Overrides.HugetlbBacked {
		resolved.Provenance.Fields[FieldHugetlbBacked] = overrideSource
	}
	resolved.MemoryMergeDisabled = input.Overrides.MemoryMergeDisabled
	if input.Overrides.MemoryMergeDisabled {
		resolved.Provenance.Fields[FieldMemoryMerge] = overrideSource
	}
	resolved.TPM = input.Overrides.TPM
	if input.Overrides.TPM {
		resolved.Provenance.Fields[FieldTPM] = overrideSource
	}
	if input.Overrides.MemoryMiB != 0 {
		resolved.MemoryMiB = input.Overrides.MemoryMiB
		resolved.Provenance.Fields[FieldMemory] = overrideSource
	}

	if input.Overrides.AllowEgress {
		resolved.AllowEgress = true
		resolved.Provenance.Fields[FieldAllowEgress] = overrideSource
	}
	if len(input.Overrides.Environment) != 0 {
		for name := range input.Overrides.Environment {
			resolved.Provenance.Environment[name] = overrideSource
		}
		resolved.Provenance.Fields[FieldEnvironment] = overrideSource
	}
	resolved.ProbeOverride = cloneOverride(input.Overrides.ProbeOverride)
	resolved.Probes = vmprobe.Resolve(resolved.ImageProbes, resolved.ProbeOverride)
	if input.Overrides.ProbeOverride != nil {
		resolved.Provenance.Fields[FieldProbes] = overrideSource
	}

	if len(resolved.Publications) != 0 && !resolved.AllowEgress {
		return ResolvedMachineSpec{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "port publishing requires an egress NIC",
			Fields: []diagnostic.Field{{Label: "machine", Value: input.Name}},
			Hint:   "add '--allow-egress' when creating or running the machine",
		}
	}
	if resolved.CPUs < 1 || resolved.MemoryMiB < 1 {
		code := diagnostic.CodeInvalidInput
		if resolved.CPUs < 1 && resolved.Provenance.Fields[FieldCPUs] == SourceImage ||
			resolved.MemoryMiB < 1 && resolved.Provenance.Fields[FieldMemory] == SourceImage {
			code = diagnostic.CodeCorrupt
		}
		return ResolvedMachineSpec{}, &diagnostic.Error{
			Code: code, Summary: "machine resources are invalid",
			Fields: []diagnostic.Field{
				{Label: "machine", Value: input.Name},
				{Label: "resolved CPUs", Value: strconv.Itoa(resolved.CPUs)},
				{Label: "resolved memory", Value: fmt.Sprintf("%d MiB", resolved.MemoryMiB)},
				{Label: "expected", Value: "CPUs and memory greater than zero"},
			},
			Cause: ErrInvalidResources,
		}
	}

	canonical := domain.Machine{NICs: resolved.NICs}
	domain.NormalizeMachineNICs(&canonical)
	resolved.NICs = canonical.NICs
	environment, err := ResolveEnvironment(input.Overrides.Environment)
	if err != nil {
		return ResolvedMachineSpec{}, err
	}
	resolved.Environment = environment
	return resolved, nil
}

// ResolveEnvironment validates and copies the effective guest environment.
func ResolveEnvironment(overrides map[string]string) (map[string]string, error) {
	resolved := make(map[string]string)
	maps.Copy(resolved, overrides)
	if err := guestenv.Validate(resolved); err != nil {
		return nil, err
	}
	return resolved, nil
}

func cloneRegistration(value *domain.ProbeRegistration) *domain.ProbeRegistration {
	if value == nil {
		return nil
	}
	return &domain.ProbeRegistration{
		Version: value.Version, Readiness: cloneProbe(value.Readiness), Health: cloneProbe(value.Health),
	}
}

func cloneOverride(value *domain.ProbeOverride) *domain.ProbeOverride {
	if value == nil {
		return nil
	}
	return &domain.ProbeOverride{
		Version:   value.Version,
		Readiness: cloneProbe(value.Readiness), ReadinessDisabled: value.ReadinessDisabled,
		Health: cloneProbe(value.Health), HealthDisabled: value.HealthDisabled,
	}
}

func cloneProbe(value *domain.ProbeSpec) *domain.ProbeSpec {
	if value == nil {
		return nil
	}
	result := *value
	result.Command = append([]string(nil), value.Command...)
	result.SuccessStatuses = append([]int(nil), value.SuccessStatuses...)
	return &result
}
