// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import (
	"maps"
	"reflect"
	"slices"

	"github.com/NVIDIA/vmctl/internal/domain"
)

// FirstMachineDifference reports the first canonical desired field that does
// not match its durable machine registration. Runtime and observation fields
// are intentionally excluded.
func FirstMachineDifference(spec ResolvedMachineSpec, machine domain.Machine) (Field, bool) {
	differences := MachineDifferences(spec, machine)
	if len(differences) == 0 {
		return "", false
	}
	return differences[0], true
}

// MachineDifferences reports every canonical desired field that does not
// match its durable machine registration in deterministic field order.
// Runtime and observation fields are intentionally excluded.
func MachineDifferences(spec ResolvedMachineSpec, machine domain.Machine) []Field {
	var differences []Field
	if spec.ID != machine.ID || spec.Name != machine.Name || spec.VsockCID != machine.VsockCID {
		differences = append(differences, FieldIdentity)
	}
	if spec.Stack != machine.Stack {
		differences = append(differences, FieldStack)
	}
	if spec.Image.Tag != machine.Image || spec.Image.ID != machine.BackingImageID || spec.Image.Hash != machine.BackingImageHash {
		differences = append(differences, FieldImage)
	}
	if spec.Arch != machine.Arch {
		differences = append(differences, FieldArch)
	}
	machineTypeChanged := !domain.MachineTypeMatches(spec.MachineType, machine.MachineType, machine.Arch)
	// Board options are encoded in the resolved QEMU machine type.
	if spec.BoardType != machine.BoardType || (spec.BoardType != "" && machineTypeChanged) {
		differences = append(differences, FieldBoardType)
	} else if machineTypeChanged {
		differences = append(differences, FieldMachineType)
	}
	if spec.CPUModel != machine.CPUModel {
		differences = append(differences, FieldCPUModel)
	}
	if spec.SMBIOSManufacturer != machine.SMBIOSManufacturer {
		differences = append(differences, FieldSMBIOSManufacturer)
	}
	if spec.SMBIOSProduct != machine.SMBIOSProduct {
		differences = append(differences, FieldSMBIOSProduct)
	}
	if spec.SMBIOSSerial != machine.SMBIOSSerial {
		differences = append(differences, FieldSMBIOSSerial)
	}
	if spec.CPUs != machine.CPUs {
		differences = append(differences, FieldCPUs)
	}
	if spec.HugetlbBacked != machine.HugetlbBacked {
		differences = append(differences, FieldHugetlbBacked)
	}
	if spec.MemoryMergeDisabled != machine.MemoryMergeDisabled {
		differences = append(differences, FieldMemoryMerge)
	}
	if spec.TPM != machine.TPM {
		differences = append(differences, FieldTPM)
	}
	if spec.MemoryMiB != machine.MemoryMiB {
		differences = append(differences, FieldMemory)
	}
	if domain.EffectiveDiskController(spec.Disk.Controller) != domain.EffectiveDiskController(machine.PrimaryDisk.Controller) {
		differences = append(differences, FieldDiskController)
	}
	if spec.NICModel != machine.NICModel {
		differences = append(differences, FieldNICModel)
	}
	if spec.Firmware != machine.Firmware || spec.FirmwareImage != machine.FirmwareImage || spec.FirmwareDigest != machine.FirmwareDigest {
		differences = append(differences, FieldFirmware)
	}
	if !slices.Equal(spec.BootOrder, machine.BootOrder) {
		differences = append(differences, FieldBootOrder)
	}
	if !slices.Equal(spec.NetbootProtocols, machine.NetbootProtocols) {
		differences = append(differences, FieldNetbootProtocols)
	}
	if !slices.Equal(spec.NICs, machine.NICs) {
		differences = append(differences, FieldNICs)
	}
	if spec.AllowEgress != machine.AllowEgress {
		differences = append(differences, FieldAllowEgress)
	}
	if !slices.Equal(spec.Publications, machine.Publications) {
		differences = append(differences, FieldPublications)
	}
	if !maps.Equal(spec.Environment, machine.Env) {
		differences = append(differences, FieldEnvironment)
	}
	if spec.BootOnceNetwork != machine.BootOnceNetwork {
		differences = append(differences, FieldBootOnceNetwork)
	}
	if spec.SSHUser != machine.SSHUser {
		differences = append(differences, FieldSSHUser)
	}
	if !reflect.DeepEqual(spec.ImageProbes, machine.ImageProbes) ||
		!reflect.DeepEqual(spec.ProbeOverride, machine.ProbeOverride) ||
		!reflect.DeepEqual(spec.Probes, machine.Probes) {
		differences = append(differences, FieldProbes)
	}
	return differences
}
