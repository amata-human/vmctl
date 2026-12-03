// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/architecture"
	vmbuild "github.com/NVIDIA/vmctl/internal/build"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
)

func (c Config) Validate() error {
	if c.Version == FormatVersionV1 {
		return c.validateV1()
	}
	version := c.Version
	if version == "" {
		version = FormatVersion
	}
	if !supportedFormatVersion(version) {
		return fmt.Errorf("stack format version %q is unsupported; supported versions are %s", c.Version, supportedFormatVersionsDescription())
	}
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("stack name must not be empty")
	}
	if len(c.Images) == 0 && len(c.Networks) == 0 && len(c.Volumes) == 0 && len(c.VMs) == 0 && len(c.Devices) == 0 {
		return errors.New("stack must define at least one image, network, volume, device, or VM")
	}
	if version != FormatVersion && len(c.Images) != 0 {
		return fmt.Errorf("stack format %s does not support top-level images; declare builds under each VM image", version)
	}
	for tag, image := range c.Images {
		if strings.TrimSpace(tag) == "" || image.Build == "" {
			return fmt.Errorf("image %q requires build", tag)
		}
		if err := validateBuildDirectory(tag, image.Build); err != nil {
			return err
		}
	}
	linkOwners := make(map[string]string)
	for _, name := range SortedKeys(c.Networks) {
		network := c.Networks[name]
		if network.MTU != 0 && (network.MTU < 576 || network.MTU > 65535) {
			return fmt.Errorf("network %q MTU must be between 576 and 65535", name)
		}
		if network.External && network.Name == "" {
			return fmt.Errorf("external network %q requires name", name)
		}
		if network.External && network.Options != nil {
			return fmt.Errorf("external network %q cannot declare network options", name)
		}
		if network.Link == nil {
			continue
		}
		if version != FormatVersionV3 && version != FormatVersionV4 && version != FormatVersionV5 && version != FormatVersionV6 && version != FormatVersionV7 {
			return fmt.Errorf("network %q link requires stack format 0.3", name)
		}
		if network.External {
			return fmt.Errorf("external network %q cannot declare a managed link", name)
		}
		iface := network.Link.Interface
		if iface == "" || strings.TrimSpace(iface) != iface || len(iface) > 15 {
			return fmt.Errorf("network %q link interface must be a Linux interface name of 1–15 characters", name)
		}
		if owner, exists := linkOwners[iface]; exists {
			return fmt.Errorf("networks %q and %q both link interface %q", owner, name, iface)
		}
		linkOwners[iface] = name
	}
	if len(c.Volumes) != 0 && version != FormatVersionV4 && version != FormatVersionV5 && version != FormatVersionV6 && version != FormatVersionV7 {
		return fmt.Errorf("top-level volumes require stack format 0.4")
	}
	for _, name := range SortedKeys(c.Volumes) {
		configured := c.Volumes[name]
		if strings.TrimSpace(name) == "" || strings.Contains(name, "/") {
			return fmt.Errorf("volume name %q must be a non-empty local name without '/'", name)
		}
		if _, err := configured.sizeInBytes(); err != nil {
			return fmt.Errorf("volume %q: %w", name, err)
		}
	}
	published := make(map[string]string)
	powerOwners := make(map[string]string)
	volumeOwners := make(map[string]string)
	builds := make(map[string]ImageBuildDefinition)
	buildOwners := make(map[string]string)
	for _, name := range SortedKeys(c.VMs) {
		vm := c.VMs[name]
		if err := vm.validateBoard(); err != nil {
			return fmt.Errorf("VM %q: %w", name, err)
		}
		if err := domain.ValidateDiskController(name, "primary disk", vm.Disk.Controller); err != nil {
			return err
		}
		if vm.FirmwareImage != nil {
			if version != FormatVersionV5 && version != FormatVersionV6 && version != FormatVersionV7 {
				return fmt.Errorf("VM %q firmware image requires stack format 0.5", name)
			}
			if vm.Firmware != "" || strings.TrimSpace(vm.FirmwareImage.Image) == "" {
				return fmt.Errorf("VM %q firmware requires exactly one path or image", name)
			}
			if _, err := ociregistry.ParseReference(vm.FirmwareImage.Image, false); err != nil {
				return fmt.Errorf("VM %q firmware image: %w", name, err)
			}
		}

		if strings.TrimSpace(vm.Image) == "" {
			if vm.imageTagSet {
				return fmt.Errorf("VM %q image tag must not be empty", name)
			}
			return fmt.Errorf("VM %q requires image", name)
		}
		if version == FormatVersion && vm.imageObject {
			return fmt.Errorf("VM %q image build requires stack format 0.2", name)
		}
		if vm.imageObject && vm.ImageBuild == nil {
			return fmt.Errorf("VM %q image mapping requires build", name)
		}
		imageName := vm.Image
		if version == FormatVersionV7 && vm.HasExplicitImageReference() {
			reference, registry, err := RegistryImageReference(vm.Image, vm.ImageBuild != nil)
			if err != nil {
				return fmt.Errorf("VM %q image: %w", name, err)
			}
			if registry {
				imageName = reference.Name()
			}
		}
		if vm.ImageBuild != nil {
			if version == FormatVersionV7 {
				if err := validateImageBuildPath(c.Name, name, vm.ImageBuild.Path); err != nil {
					return err
				}
			} else if strings.TrimSpace(vm.ImageBuild.Path) == "" {
				return fmt.Errorf("VM %q image build requires path", name)
			}
			if err := vmimage.ValidateBuildArguments(vm.ImageBuild.Args); err != nil {
				return fmt.Errorf("VM %q image build arguments: %w", name, err)
			}
			if version != FormatVersionV7 {
				if err := validateBuildDirectory(vm.Image, vm.ImageBuild.Path); err != nil {
					return err
				}
			}
			definition := ImageBuildDefinition{Tag: imageName, Path: vm.ImageBuild.Path, Arguments: vm.ImageBuild.Args}
			if existing, exists := builds[imageName]; exists && !sameImageBuild(existing, definition) {
				return fmt.Errorf("VM %q and VM %q declare different builds for image %q", buildOwners[imageName], name, imageName)
			}
			builds[imageName] = definition
			buildOwners[imageName] = name
		}
		if vm.SMBIOS != nil && vm.SMBIOS.Manufacturer == "" && vm.SMBIOS.Product == "" && vm.SMBIOS.Serial == "" {
			return fmt.Errorf("VM %q smbios must set at least one of manufacturer, product, or serial", name)
		}
		if len(vm.Volumes) != 0 && version != FormatVersionV4 && version != FormatVersionV5 && version != FormatVersionV6 && version != FormatVersionV7 {
			return fmt.Errorf("VM %q volumes require stack format 0.4", name)
		}
		for _, attachment := range vm.Volumes {
			if err := domain.ValidateDiskController(name, attachment.Source, attachment.Controller); err != nil {
				return err
			}
			if strings.TrimSpace(attachment.Source) == "" {
				return fmt.Errorf("VM %q has a volume without a source", name)
			}
			if _, exists := c.Volumes[attachment.Source]; !exists {
				return fmt.Errorf("VM %q references unknown volume %q", name, attachment.Source)
			}
			if owner, exists := volumeOwners[attachment.Source]; exists {
				return fmt.Errorf("VM %q and VM %q both attach volume %q", owner, name, attachment.Source)
			}
			volumeOwners[attachment.Source] = name
		}
		if _, err := architecture.Selection(vm.Arch); err != nil {
			return fmt.Errorf("VM %q architecture: %w", name, err)
		}
		if _, err := acceleration.Parse(vm.Accelerator); err != nil {
			return fmt.Errorf("VM %q accelerator: %w", name, err)
		}
		if err := domain.ValidateBootOrder(name, vm.BootOrderSources()); err != nil {
			return err
		}
		if err := validateNetboot(name, vm); err != nil {
			return err
		}
		if err := validateMemoryMerge(vm); err != nil {
			return fmt.Errorf("VM %q %w", name, err)
		}
		if _, err := vm.ResolveEnv(func(string) (string, bool) { return "", true }); err != nil {
			return fmt.Errorf("VM %q env: %w", name, err)
		}
		seenNetworks := make(map[string]bool, len(vm.NICs))
		seenMACs := make(map[string]bool, len(vm.NICs))
		for _, nic := range vm.NICs {
			if nic.Network == "" {
				return fmt.Errorf("VM %q has a NIC without a network", name)
			}
			if seenNetworks[nic.Network] {
				return fmt.Errorf("VM %q attaches network %q more than once", name, nic.Network)
			}
			seenNetworks[nic.Network] = true
			if nic.MAC != "" && seenMACs[nic.MAC] {
				return fmt.Errorf("VM %q uses MAC %q more than once", name, nic.MAC)
			}
			seenMACs[nic.MAC] = nic.MAC != ""
		}
		if vm.CPUs < 0 || vm.MemoryMiB < 0 {
			return fmt.Errorf("VM %q CPU and memory overrides must be positive", name)
		}
		if len(vm.Publish) != 0 && !vm.AllowEgress {
			return fmt.Errorf("VM %q publish requires allow_egress: true", name)
		}
		for _, publication := range vm.Publish {
			if publication.Protocol != "tcp" {
				return fmt.Errorf("VM %q publication protocol must be tcp", name)
			}
			if publication.HostPort < 1 || publication.HostPort > 65535 || publication.GuestPort < 1 || publication.GuestPort > 65535 {
				return fmt.Errorf("VM %q publication ports must be between 1 and 65535", name)
			}
			key := fmt.Sprintf("%s/%d", publication.Protocol, publication.HostPort)
			if owner, exists := published[key]; exists {
				return fmt.Errorf("VM %q and VM %q both publish host port %d/%s", owner, name, publication.HostPort, publication.Protocol)
			}
			published[key] = name
		}
		if vm.ReadyTimeout != "" {
			if _, err := time.ParseDuration(vm.ReadyTimeout); err != nil {
				return fmt.Errorf("VM %q has invalid ready_timeout: %w", name, err)
			}
		}
		if vm.WaitReady && vm.Probes != nil && vm.Probes.Override.ReadinessDisabled {
			return fmt.Errorf("VM %q wait_ready conflicts with a disabled readiness probe", name)
		}
		for _, dependency := range vm.DependsOn {
			if dependency == name {
				return fmt.Errorf("VM %q depends on itself", name)
			}
			if _, ok := c.VMs[dependency]; !ok {
				return fmt.Errorf("VM %q references unknown dependency %q", name, dependency)
			}
		}
		if vm.PowerTarget != "" {
			if vm.PowerTarget == name {
				return fmt.Errorf("VM %q cannot use itself as power_target", name)
			}
			if _, ok := c.VMs[vm.PowerTarget]; !ok {
				return fmt.Errorf("VM %q references unknown power_target %q", name, vm.PowerTarget)
			}
			if owner, exists := powerOwners[vm.PowerTarget]; exists {
				return fmt.Errorf("VM %q and VM %q both control power_target %q", owner, name, vm.PowerTarget)
			}
			powerOwners[vm.PowerTarget] = name
		}
	}
	if err := c.validateDevices(); err != nil {
		return err
	}
	_, err := c.ResourceOrder()
	return err
}

func validateBuildDirectory(tag, directory string) error {
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		return fmt.Errorf("image %q build directory %q: %w", tag, directory, err)
	}
	if !directoryInfo.IsDir() {
		return fmt.Errorf("image %q build directory %q is not a directory", tag, directory)
	}
	entrypoint := filepath.Join(directory, vmbuild.Entrypoint)
	fileInfo, err := os.Stat(entrypoint)
	if err != nil {
		return fmt.Errorf("image %q build entrypoint %q: %w", tag, entrypoint, err)
	}
	if fileInfo.IsDir() {
		return fmt.Errorf("image %q build entrypoint %q is not a file", tag, entrypoint)
	}
	return nil
}

func sameImageBuild(left, right ImageBuildDefinition) bool {
	if left.Path != right.Path || len(left.Arguments) != len(right.Arguments) {
		return false
	}
	for name, value := range left.Arguments {
		rightValue, exists := right.Arguments[name]
		if !exists || rightValue != value {
			return false
		}
	}
	return true
}

// validateNetboot checks a VM's netboot protocol set. EDK2 has runtime
// (fw_cfg) switches for its IPv4 and IPv6 PXE support but none for UEFI HTTP
// boot, so PXE alone cannot be selected.
// validateMemoryMerge rejects a VM that selects QEMU memory merging both
// through memory_merge and through a mem-merge property in machine_type, so
// the effective setting has one owner.
func validateMemoryMerge(vm VMConfig) error {
	if vm.MemoryMerge == nil {
		return nil
	}
	// Every part is checked: QEMU also accepts the property-first form
	// "mem-merge=off,type=virt", where the first part is not the machine name.
	for _, property := range strings.Split(vm.MachineType, ",") {
		if strings.HasPrefix(property, "mem-merge=") {
			return fmt.Errorf("memory_merge conflicts with %q in machine_type; set only one", property)
		}
	}
	return nil
}

func validateNetboot(name string, vm VMConfig) error {
	if vm.Netboot == nil {
		return nil
	}
	protocols := vm.Netboot.Protocols
	if len(protocols) == 0 {
		return fmt.Errorf("VM %q netboot.protocols must list %q, or %q and %q", name, domain.NetbootProtocolHTTP, domain.NetbootProtocolPXE, domain.NetbootProtocolHTTP)
	}
	seen := map[string]bool{}
	for _, protocol := range protocols {
		switch protocol {
		case domain.NetbootProtocolPXE, domain.NetbootProtocolHTTP:
		default:
			return fmt.Errorf("VM %q netboot.protocols %q is unsupported; use %q or %q", name, protocol, domain.NetbootProtocolPXE, domain.NetbootProtocolHTTP)
		}
		if seen[protocol] {
			return fmt.Errorf("VM %q netboot.protocols lists %q more than once", name, protocol)
		}
		seen[protocol] = true
	}
	if !seen[domain.NetbootProtocolHTTP] {
		return fmt.Errorf("VM %q netboot.protocols cannot disable %q: EDK2 firmware has no runtime setting that turns off UEFI HTTP boot; list %q, or %q and %q", name, domain.NetbootProtocolHTTP, domain.NetbootProtocolHTTP, domain.NetbootProtocolPXE, domain.NetbootProtocolHTTP)
	}
	if vm.NetbootProtocols() != nil && vm.Firmware == "" && vm.FirmwareImage == nil {
		return fmt.Errorf("VM %q netboot.protocols %v requires firmware", name, protocols)
	}
	return nil
}

var boardOptionKey = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]*$`)

func (vm VMConfig) validateBoard() error {
	if vm.Board == nil {
		return nil
	}
	if vm.Board.Type != domain.BlueFieldBMCBoard {
		return fmt.Errorf("unknown board %q", vm.Board.Type)
	}
	for _, key := range SortedKeys(vm.Board.Options) {
		if !boardOptionKey.MatchString(key) || key == "accel" || key == "type" {
			return fmt.Errorf("invalid or reserved board.options key %q", key)
		}
		if strings.ContainsRune(vm.Board.Options[key], 0) {
			return fmt.Errorf("board.options value for %q contains NUL", key)
		}
	}
	if vm.Firmware == "" && vm.FirmwareImage == nil {
		return errors.New("bluefield3-bmc requires boot flash in firmware")
	}
	switch {
	case vm.MachineType != "":
		return errors.New("bluefield3-bmc supplies machine_type; omit machine_type")
	case vm.CPUModel != "":
		return errors.New("bluefield3-bmc supplies cpu_model; omit cpu_model")
	case vm.Arch != "" && vm.Arch != "aarch64" && vm.Arch != "arm64":
		return fmt.Errorf("bluefield3-bmc requires arch aarch64, got %q", vm.Arch)
	case vm.Accelerator != "" && vm.Accelerator != "tcg":
		return fmt.Errorf("bluefield3-bmc requires accelerator tcg, got %q", vm.Accelerator)
	case vm.MemoryMiB != 0 && vm.MemoryMiB != 1024:
		return fmt.Errorf("bluefield3-bmc requires memory_mib 1024, got %d", vm.MemoryMiB)
	case vm.CPUs != 0 && vm.CPUs != 2:
		return fmt.Errorf("bluefield3-bmc requires cpus 2, got %d", vm.CPUs)
	case len(vm.NICs) > 1:
		return fmt.Errorf("bluefield3-bmc supports at most one management NIC, got %d", len(vm.NICs))
	case len(vm.NICs) > 0 && vm.AllowEgress:
		return errors.New("bluefield3-bmc cannot combine a management NIC with host egress")
	}
	for _, option := range []struct {
		name string
		set  bool
	}{
		{"nic_model", vm.NICModel != ""}, {"tpm", vm.TPM != nil}, {"hugetlb_backed", vm.HugetlbBacked},
		{"wait_ready", vm.WaitReady}, {"volumes", len(vm.Volumes) > 0},
		{"netboot", vm.Netboot != nil}, {"disk.controller", vm.Disk.Controller != ""}, {"smbios", vm.SMBIOS != nil},
	} {
		if option.set {
			return fmt.Errorf("bluefield3-bmc does not support %s", option.name)
		}
	}
	return nil
}

// WithBoardDefaults resolves the platform used by image, firmware and machine selection.
func (vm VMConfig) WithBoardDefaults() VMConfig {
	if vm.Board != nil && vm.Board.Type == domain.BlueFieldBMCBoard {
		vm.Arch = "aarch64"
		vm.MachineType = domain.BlueFieldBMCMachine
		for _, key := range SortedKeys(vm.Board.Options) {
			vm.MachineType += "," + key + "=" + strings.ReplaceAll(vm.Board.Options[key], ",", ",,")
		}
		vm.CPUs = 2
		vm.MemoryMiB = 1024
	}
	return vm
}
