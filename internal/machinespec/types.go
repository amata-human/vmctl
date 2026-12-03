// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinespec

import "github.com/NVIDIA/vmctl/internal/domain"

type Source string

const (
	SourcePlatform Source = "platform"
	SourceImage    Source = "image"
	SourceStack    Source = "stack"
	SourceCommand  Source = "command"
)

type Field string

const (
	FieldIdentity           Field = "identity"
	FieldStack              Field = "stack"
	FieldImage              Field = "image"
	FieldArch               Field = "architecture"
	FieldBoardType          Field = "board"
	FieldMachineType        Field = "machine-type"
	FieldCPUModel           Field = "cpu-model"
	FieldSMBIOSManufacturer Field = "smbios-manufacturer"
	FieldSMBIOSProduct      Field = "smbios-product"
	FieldSMBIOSSerial       Field = "smbios-serial"
	FieldCPUs               Field = "cpus"
	FieldMemory             Field = "memory"
	FieldMemoryMerge        Field = "memory-merge"
	FieldHugetlbBacked      Field = "hugetlb-backed"
	FieldTPM                Field = "tpm"
	FieldNICModel           Field = "nic-model"
	FieldDiskController     Field = "disk-controller"
	FieldFirmware           Field = "firmware"
	FieldBootOrder          Field = "boot-order"
	FieldNetbootProtocols   Field = "netboot-protocols"
	FieldNICs               Field = "nics"
	FieldAllowEgress        Field = "allow-egress"
	FieldPublications       Field = "publications"
	FieldEnvironment        Field = "environment"
	FieldBootOnceNetwork    Field = "boot-once-network"
	FieldVsockCID           Field = "vsock-cid"
	FieldSSHUser            Field = "ssh-user"
	FieldProbes             Field = "probes"
)

type Overrides struct {
	BoardType           string
	MachineType         string
	Arch                string
	CPUModel            string
	SMBIOSManufacturer  string
	SMBIOSProduct       string
	SMBIOSSerial        string
	NICModel            string
	Disk                domain.DiskAttachment
	Firmware            string
	BootOrder           []string
	NetbootProtocols    []string
	CPUs                int
	MemoryMergeDisabled bool
	HugetlbBacked       bool
	TPM                 bool
	MemoryMiB           int
	AllowEgress         bool
	Environment         map[string]string
	ProbeOverride       *domain.ProbeOverride
	Source              Source
}

type Input struct {
	ID       string
	Name     string
	Stack    string
	Source   Source
	VsockCID uint32
	// HostArchitecture is a Go or canonical architecture name. Adapters set it
	// from the runtime host; empty retains x86_64 for dependency-neutral callers.
	HostArchitecture string

	Image       *domain.Image
	ImageSource Source

	NICs         []domain.MachineNIC
	Publications []domain.PortPublication
	Overrides    Overrides
}

type ImageIdentity struct {
	ID   string
	Tag  string
	Hash string
}

type Provenance struct {
	Fields      map[Field]Source
	Environment map[string]Source
}

type ResolvedMachineSpec struct {
	Platform *domain.ResolvedPlatform
	ID       string
	Name     string
	Stack    string

	Image ImageIdentity

	BoardType           string
	Arch                string
	MachineType         string
	CPUModel            string
	SMBIOSManufacturer  string
	SMBIOSProduct       string
	SMBIOSSerial        string
	CPUs                int
	MemoryMergeDisabled bool
	HugetlbBacked       bool
	TPM                 bool
	MemoryMiB           int
	NICModel            string
	Disk                domain.DiskAttachment
	Firmware            string
	FirmwareImage       string
	FirmwareDigest      string
	BootOrder           []string
	NetbootProtocols    []string

	NICs         []domain.MachineNIC
	AllowEgress  bool
	Publications []domain.PortPublication
	Environment  map[string]string

	BootOnceNetwork bool
	VsockCID        uint32
	SSHUser         string
	ImageProbes     *domain.ProbeRegistration
	ProbeOverride   *domain.ProbeOverride
	Probes          *domain.ProbeRegistration

	Provenance Provenance
}
