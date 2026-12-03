// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/stackschema"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
)

type Config struct {
	Version      string                   `yaml:"version"`
	Name         string                   `yaml:"name,omitempty"`
	Images       map[string]ImageConfig   `yaml:"images,omitempty"`
	Networks     map[string]NetworkConfig `yaml:"networks,omitempty"`
	Devices      map[string]DeviceConfig  `yaml:"devices,omitempty"`
	Volumes      map[string]VolumeConfig  `yaml:"volumes,omitempty"`
	VMs          map[string]VMConfig      `yaml:"vms,omitempty"`
	Source       string                   `yaml:"-"`
	SourceDigest string                   `yaml:"-"`
	// v1Document owns format 1.0 serialization, including arbitrary metadata,
	// source locations, and omitted-versus-explicit distinctions. The exported
	// fields are its execution projection; changing them does not edit the source
	// document. Format 1.0 callers must reload edited declarations before emission.
	v1Document        *stackschema.Document
	DeviceDefinitions map[string]DeviceDefinition `yaml:"-"`
}

const (
	FormatVersion   = "0.1"
	FormatVersionV2 = "0.2"
	FormatVersionV3 = "0.3"
	FormatVersionV4 = "0.4"
	FormatVersionV5 = "0.5"
	FormatVersionV6 = "0.6"
	FormatVersionV7 = "0.7"
	FormatVersionV1 = "1.0"
)

type ImageConfig struct {
	Build string `yaml:"build"`
}

type VMImageBuildConfig struct {
	Path string            `yaml:"path"`
	Args map[string]string `yaml:"args,omitempty"`
}

type vmImageObject struct {
	Tag   string              `yaml:"tag,omitempty"`
	Build *VMImageBuildConfig `yaml:"build"`
}

type ImageBuildDefinition struct {
	Tag       string
	Path      string
	Arguments map[string]string
}

type NetworkConfig struct {
	Name     string                `yaml:"name,omitempty"`
	MTU      int                   `yaml:"mtu,omitempty"`
	External bool                  `yaml:"external,omitempty"`
	Link     *NetworkLinkConfig    `yaml:"link,omitempty"`
	Options  *NetworkOptionsConfig `yaml:"options,omitempty"`
}

type NetworkOptionsConfig struct {
	ForwardLLDP bool `yaml:"forward-lldp"`
}

func (n NetworkConfig) networkOptions() domain.NetworkOptions {
	if n.Options == nil {
		return domain.NetworkOptions{}
	}
	return domain.NetworkOptions{ForwardLLDP: n.Options.ForwardLLDP}
}

type NetworkLinkConfig struct {
	Interface string `yaml:"interface"`
}

type VolumeConfig struct {
	Size      string `yaml:"size"`
	SizeBytes int64  `yaml:"-"`
}

func (v VolumeConfig) sizeInBytes() (int64, error) {
	size, err := vmvolume.ParseSize(v.Size)
	if err != nil {
		return 0, err
	}
	if v.SizeBytes != 0 && v.SizeBytes != size {
		return 0, errors.New("normalized size is inconsistent")
	}
	return size, nil
}

// DiskConfig is the normalized primary attachment configured by volumes.default.
type DiskConfig struct {
	Controller string `yaml:"controller,omitempty"`
}

type VMVolumeConfig struct {
	Name       string `yaml:"-"`
	Controller string `yaml:"controller,omitempty"`
	Source     string `yaml:"source"`
	ReadOnly   bool   `yaml:"read_only,omitempty"`

	attachmentName string
}

// BoardConfig selects a hardware profile and its QEMU machine options.
type BoardConfig struct {
	Type    string            `yaml:"type"`
	Options map[string]string `yaml:"options,omitempty"`
}

// VMConfig describes a VM declared by a stack. Its stackdiff tags record the
// effect that changing each normalized field has on an existing guest: none is
// orchestration-only, reconcile has field-specific behavior, restart preserves
// the machine but recycles an active guest, and recreate requires stack teardown.
type VMConfig struct {
	Image         string                      `yaml:"-" stackdiff:"recreate"`
	ImageBuild    *VMImageBuildConfig         `yaml:"-" stackdiff:"recreate"`
	imageObject   bool                        `yaml:"-"`
	imageTagSet   bool                        `yaml:"-"`
	imageInferred bool                        `yaml:"-"`
	Arch          string                      `yaml:"arch,omitempty" stackdiff:"recreate"`
	Accelerator   string                      `yaml:"accelerator,omitempty" stackdiff:"restart"`
	Board         *BoardConfig                `yaml:"board,omitempty" stackdiff:"recreate"`
	MachineType   string                      `yaml:"machine_type,omitempty" stackdiff:"restart"`
	CPUModel      string                      `yaml:"cpu_model,omitempty" stackdiff:"recreate"`
	SMBIOS        *SMBIOSConfig               `yaml:"smbios,omitempty" stackdiff:"recreate"`
	NICModel      string                      `yaml:"nic_model,omitempty" stackdiff:"recreate"`
	Disk          DiskConfig                  `yaml:"-" stackdiff:"recreate"`
	FirmwareImage *FirmwareImageConfig        `yaml:"-" stackdiff:"recreate"`
	Firmware      string                      `yaml:"-" stackdiff:"recreate"`
	BootOrder     []BootOrderEntry            `yaml:"boot_order,omitempty" stackdiff:"reconcile"`
	Netboot       *NetbootConfig              `yaml:"netboot,omitempty" stackdiff:"recreate"`
	CPUs          int                         `yaml:"cpus,omitempty" stackdiff:"restart"`
	HugetlbBacked bool                        `yaml:"hugetlb_backed,omitempty" stackdiff:"restart"`
	MemoryMerge   *bool                       `yaml:"memory_merge,omitempty" stackdiff:"restart"`
	TPM           *TPMConfig                  `yaml:"tpm,omitempty" stackdiff:"restart"`
	MemoryMiB     int                         `yaml:"memory_mib,omitempty" stackdiff:"restart"`
	NICs          []NICConfig                 `yaml:"nics,omitempty" stackdiff:"reconcile"`
	Devices       map[string]VMDeviceConfig   `yaml:"devices,omitempty" stackdiff:"restart"`
	InlineDevices map[string]DeviceDefinition `yaml:"-" stackdiff:"none"`
	// MaxNICSlots retains the format 1.0 frontend contract only. Legacy formats
	// use persisted PCI topology and reject max_nic_slots during decoding.
	MaxNICSlots  *int                    `yaml:"-" stackdiff:"recreate"`
	Volumes      []VMVolumeConfig        `yaml:"-" stackdiff:"restart"`
	AllowEgress  bool                    `yaml:"allow_egress,omitempty" stackdiff:"recreate"`
	Publish      []PortPublicationConfig `yaml:"publish,omitempty" stackdiff:"recreate"`
	Env          map[string]EnvValue     `yaml:"env,omitempty" stackdiff:"recreate"`
	WaitReady    bool                    `yaml:"wait_ready,omitempty" stackdiff:"none"`
	ReadyTimeout string                  `yaml:"ready_timeout,omitempty" stackdiff:"none"`
	Probes       *ProbeConfig            `yaml:"probes,omitempty" stackdiff:"recreate"`
	DependsOn    []string                `yaml:"depends_on,omitempty" stackdiff:"none"`
	PowerTarget  string                  `yaml:"power_target,omitempty" stackdiff:"none"`

	volumesMapping bool
}

// TPMConfig attaches a persistent TPM 2.0 to a VM when present. It has no
// options yet; the mapping form leaves room for TPM settings without another
// schema change.
type TPMConfig struct{}

// BootOrderEntry selects one device class. Protocol choice belongs to Netboot.
// Mapping entries leave room for explicit device selectors in future formats.
type BootOrderEntry struct {
	Source string `yaml:"source"`
}

// BootOrderSources adapts YAML entries to the durable device-priority policy.
func (vm VMConfig) BootOrderSources() []string {
	if vm.BootOrder == nil {
		return nil
	}
	sources := make([]string, len(vm.BootOrder))
	for index, entry := range vm.BootOrder {
		sources[index] = entry.Source
	}
	return sources
}

// NetbootConfig selects the network boot protocols a VM's UEFI firmware
// enables. Protocols is a set, not an order.
type NetbootConfig struct {
	Protocols []string `yaml:"protocols"`
}

// NetbootProtocols returns the VM's enabled network boot protocols in their
// stored form, nil for the firmware default.
func (vm VMConfig) NetbootProtocols() []string {
	if vm.Netboot == nil {
		return nil
	}
	return domain.CanonicalNetbootProtocols(vm.Netboot.Protocols)
}

type SMBIOSConfig struct {
	Manufacturer string `yaml:"manufacturer,omitempty"`
	Product      string `yaml:"product,omitempty"`
	Serial       string `yaml:"serial,omitempty"`
}

type PortPublicationConfig struct {
	HostPort  int    `yaml:"host_port"`
	GuestPort int    `yaml:"guest_port"`
	Protocol  string `yaml:"protocol,omitempty"`
}

type NICConfig struct {
	Name    string `yaml:"-"`
	Network string `yaml:"network"`
	IP      string `yaml:"ip,omitempty"`
	MAC     string `yaml:"mac,omitempty"`
}

type EnvValue struct {
	Value     *string         `yaml:"value,omitempty"`
	ValueFrom *EnvValueSource `yaml:"valueFrom,omitempty"`
}

type MissingEnvironmentError struct {
	Guest string
	Host  string
}

func (e *MissingEnvironmentError) Error() string { return "required environment variable is not set" }

type EnvValueSource struct {
	Env string `yaml:"env"`
}

type ProbeConfig struct {
	Override *domain.ProbeOverride `yaml:"-"`
}

type FirmwareImageConfig struct {
	Image string `yaml:"image"`
}
