// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import (
	"maps"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestFirstMachineDifferenceCoversPersistedDesiredFields(t *testing.T) {
	ready := &domain.ProbeSpec{Provider: "ssh", Command: []string{"true"}}
	spec := ResolvedMachineSpec{
		ID: "machine-id", Name: "node", Stack: "demo",
		Image: ImageIdentity{ID: "image-id", Tag: "base", Hash: "sha256:image"},
		Arch:  "x86_64", MachineType: "q35", CPUModel: "host", SMBIOSManufacturer: "Nvidia", SMBIOSProduct: "BlueField-3 DPU", SMBIOSSerial: "MT020000010003", CPUs: 4, MemoryMiB: 2048,
		NICModel: "virtio-net-pci", Firmware: "/firmware",
		NICs:         []domain.MachineNIC{{NetworkID: "network-id", NetworkName: "default", MAC: "02:00:00:00:00:01"}},
		AllowEgress:  true,
		Publications: []domain.PortPublication{{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}},
		Environment:  map[string]string{"TOKEN": "secret"}, BootOnceNetwork: true,
		VsockCID: 42, SSHUser: "guest",
		ImageProbes:   &domain.ProbeRegistration{Version: 1, Readiness: ready},
		ProbeOverride: &domain.ProbeOverride{Version: 1, Readiness: ready},
		Probes:        &domain.ProbeRegistration{Version: 1, Readiness: ready},
	}
	machine := persistedMachine(spec)
	if field, different := FirstMachineDifference(spec, machine); different {
		t.Fatalf("equal machine differs at %q", field)
	}

	tests := []struct {
		name   string
		field  Field
		mutate func(*domain.Machine)
	}{
		{name: "identity", field: FieldIdentity, mutate: func(machine *domain.Machine) { machine.VsockCID++ }},
		{name: "stack", field: FieldStack, mutate: func(machine *domain.Machine) { machine.Stack = "other" }},
		{name: "image", field: FieldImage, mutate: func(machine *domain.Machine) { machine.BackingImageHash = "changed" }},
		{name: "architecture", field: FieldArch, mutate: func(machine *domain.Machine) { machine.Arch = "aarch64" }},
		{name: "machine type", field: FieldMachineType, mutate: func(machine *domain.Machine) { machine.MachineType = "virt" }},
		{name: "CPU model", field: FieldCPUModel, mutate: func(machine *domain.Machine) { machine.CPUModel = "max" }},
		{name: "SMBIOS manufacturer", field: FieldSMBIOSManufacturer, mutate: func(machine *domain.Machine) { machine.SMBIOSManufacturer = "other" }},
		{name: "SMBIOS product", field: FieldSMBIOSProduct, mutate: func(machine *domain.Machine) { machine.SMBIOSProduct = "other" }},
		{name: "SMBIOS serial", field: FieldSMBIOSSerial, mutate: func(machine *domain.Machine) { machine.SMBIOSSerial = "other" }},
		{name: "CPUs", field: FieldCPUs, mutate: func(machine *domain.Machine) { machine.CPUs++ }},
		{name: "memory", field: FieldMemory, mutate: func(machine *domain.Machine) { machine.MemoryMiB++ }},
		{name: "NIC model", field: FieldNICModel, mutate: func(machine *domain.Machine) { machine.NICModel = "e1000" }},
		{name: "firmware", field: FieldFirmware, mutate: func(machine *domain.Machine) { machine.Firmware = "changed" }},
		{name: "NICs", field: FieldNICs, mutate: func(machine *domain.Machine) { machine.NICs[0].IP = "192.0.2.2/24" }},
		{name: "egress", field: FieldAllowEgress, mutate: func(machine *domain.Machine) { machine.AllowEgress = false }},
		{name: "publications", field: FieldPublications, mutate: func(machine *domain.Machine) { machine.Publications[0].GuestPort++ }},
		{name: "environment", field: FieldEnvironment, mutate: func(machine *domain.Machine) { machine.Env["TOKEN"] = "changed" }},
		{name: "network boot", field: FieldBootOnceNetwork, mutate: func(machine *domain.Machine) { machine.BootOnceNetwork = false }},
		{name: "SSH user", field: FieldSSHUser, mutate: func(machine *domain.Machine) { machine.SSHUser = "root" }},
		{name: "probes", field: FieldProbes, mutate: func(machine *domain.Machine) { machine.ProbeOverride = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := persistedMachine(spec)
			test.mutate(&changed)
			field, different := FirstMachineDifference(spec, changed)
			if !different || field != test.field {
				t.Fatalf("difference = %q/%t, want %q/true", field, different, test.field)
			}
		})
	}
}

func TestMachineDifferencesReportsEveryChangedFieldInCanonicalOrder(t *testing.T) {
	spec := ResolvedMachineSpec{CPUs: 8, MemoryMiB: 16384, Firmware: "/new/firmware"}
	machine := domain.Machine{CPUs: 4, MemoryMiB: 8192, Firmware: "/old/firmware"}

	want := []Field{FieldCPUs, FieldMemory, FieldFirmware}
	if got := MachineDifferences(spec, machine); !reflect.DeepEqual(got, want) {
		t.Fatalf("MachineDifferences() = %#v, want %#v", got, want)
	}
}

func persistedMachine(spec ResolvedMachineSpec) domain.Machine {
	return domain.Machine{
		ID: spec.ID, Name: spec.Name, Stack: spec.Stack,
		Image: spec.Image.Tag, BackingImageID: spec.Image.ID, BackingImageHash: spec.Image.Hash,
		Arch: spec.Arch, MachineType: spec.MachineType, CPUModel: spec.CPUModel, SMBIOSManufacturer: spec.SMBIOSManufacturer, SMBIOSProduct: spec.SMBIOSProduct, SMBIOSSerial: spec.SMBIOSSerial,
		CPUs: spec.CPUs, MemoryMiB: spec.MemoryMiB, NICModel: spec.NICModel, Firmware: spec.Firmware,
		NICs: append([]domain.MachineNIC(nil), spec.NICs...), AllowEgress: spec.AllowEgress,
		Publications:    append([]domain.PortPublication(nil), spec.Publications...),
		Env:             maps.Clone(spec.Environment),
		BootOnceNetwork: spec.BootOnceNetwork, VsockCID: spec.VsockCID, SSHUser: spec.SSHUser,
		ImageProbes: spec.ImageProbes, ProbeOverride: spec.ProbeOverride, Probes: spec.Probes,
	}
}

func TestChangingBoardOptionsRequiresBoardRecreation(t *testing.T) {
	spec := ResolvedMachineSpec{BoardType: domain.BlueFieldBMCBoard, MachineType: domain.BlueFieldBMCMachine + ",fmc-model=new"}
	machine := persistedMachine(spec)
	machine.BoardType = spec.BoardType
	machine.MachineType = domain.BlueFieldBMCMachine + ",fmc-model=old"
	if got := MachineDifferences(spec, machine); !reflect.DeepEqual(got, []Field{FieldBoardType}) {
		t.Fatalf("board option drift = %v, want only board", got)
	}
}
