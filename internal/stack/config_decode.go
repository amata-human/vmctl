// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/stackschema"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
	"gopkg.in/yaml.v3"
)

func Load(path string) (Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Config{}, stackPathError(path, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Config{}, stackFileAccessError(abs, err)
	}
	if !info.Mode().IsRegular() {
		return Config{}, stackFileTypeError(abs, info)
	}
	data, err := os.ReadFile(abs) // #nosec G304 -- reading the user-selected stack file is the purpose of this loader
	if err != nil {
		return Config{}, stackFileAccessError(abs, err)
	}
	config, err := decode(abs, data)
	if err != nil {
		var problem *diagnostic.Error
		if errors.As(err, &problem) {
			for _, field := range problem.Fields {
				if field.Label == "source" && field.Value == abs {
					return Config{}, err
				}
			}
		}
		return Config{}, invalidStackFileError(abs, err)
	}
	return config, nil
}

func decode(abs string, data []byte) (Config, error) {
	isV1, err := isV1Document(data)
	if err != nil {
		return Config{}, stackschema.SyntaxDiagnostic(abs, err)
	}
	if isV1 {
		return decodeV1(abs, data)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return Config{}, err
	}
	if err := rejectRemovedNICCapacity(&document); err != nil {
		return Config{}, err
	}
	if err := rejectAliases(&document); err != nil {
		return Config{}, err
	}
	declaredVersion, versionDeclared, err := declaredStackVersion(&document)
	if err != nil {
		return Config{}, err
	}
	if err := validateDeviceFieldVersions(&document, declaredVersion); err != nil {
		return Config{}, err
	}
	if err := validateSMBIOSMappings(&document); err != nil {
		return Config{}, err
	}
	if err := validateNetworkMappings(&document); err != nil {
		return Config{}, err
	}
	if err := rejectCoercedStrings(&document); err != nil {
		return Config{}, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var config Config
	if err := decoder.Decode(&config); err != nil {
		return Config{}, err
	}
	if versionDeclared {
		config.Version = declaredVersion
	} else {
		config.Version = FormatVersion
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Config{}, errors.New("stack config contains multiple YAML documents")
		}
		return Config{}, err
	}
	config.Source = abs
	config.SourceDigest = ManifestDigest(data)
	base := filepath.Dir(abs)
	if config.Name == "" {
		config.Name = filepath.Base(base)
	}
	for name, device := range config.Devices {
		if device.Build != "" {
			device.Build = resolvePath(base, device.Build)
		}
		config.Devices[name] = device
	}
	for tag, image := range config.Images {
		image.Build = resolvePath(base, image.Build)
		config.Images[tag] = image
	}
	for name, network := range config.Networks {
		if network.MTU == 0 && !network.External {
			network.MTU = 1500
		}
		config.Networks[name] = network
	}
	for name, configured := range config.Volumes {
		configured.SizeBytes, err = vmvolume.ParseSize(configured.Size)
		if err != nil {
			return Config{}, fmt.Errorf("volume %q: %w", name, err)
		}
		config.Volumes[name] = configured
	}
	for _, name := range SortedKeys(config.VMs) {
		vm := config.VMs[name]
		for binding, attachment := range vm.Devices {
			sort.Strings(attachment.Lifecycle)
			vm.Devices[binding] = attachment
		}
		if vm.ImageBuild != nil {
			if config.Version == FormatVersionV7 {
				if err := validateImageBuildPath(config.Name, name, vm.ImageBuild.Path); err != nil {
					return Config{}, err
				}
			}
			vm.ImageBuild.Path = resolvePath(base, vm.ImageBuild.Path)
			if vm.Image == "" && !vm.imageTagSet {
				vm.Image = config.Name + "/" + name
				vm.imageInferred = config.Version == FormatVersionV7
			}
		}
		if config.Version == FormatVersionV7 && vm.HasExplicitImageReference() && strings.TrimSpace(vm.Image) != "" {
			reference, registry, err := RegistryImageReference(vm.Image, vm.ImageBuild != nil)
			if err != nil {
				return Config{}, fmt.Errorf("VM %q image: %w", name, err)
			}
			if registry {
				vm.Image = reference.Name()
			}
		}
		if vm.Arch != "" {
			selectedArchitecture, archErr := architecture.Selection(vm.Arch)
			if archErr != nil {
				return Config{}, fmt.Errorf("VM %q architecture: %w", name, archErr)
			}
			vm.Arch = selectedArchitecture
		}
		if vm.Accelerator != "" {
			selectedAccelerator, acceleratorErr := acceleration.Parse(vm.Accelerator)
			if acceleratorErr != nil {
				return Config{}, fmt.Errorf("VM %q accelerator: %w", name, acceleratorErr)
			}
			vm.Accelerator = string(selectedAccelerator)
		}
		if vm.Firmware != "" {
			vm.Firmware = resolvePath(base, vm.Firmware)
		}
		// Formats 0.6 and 0.7 distinguish an explicit empty list from omission/null.
		// Older formats retain their existing empty-list default.
		if vm.NICs == nil || config.Version != FormatVersionV6 && config.Version != FormatVersionV7 && len(vm.NICs) == 0 {
			vm.NICs = []NICConfig{{Network: "default"}}
		}
		for index := range vm.NICs {
			nic := &vm.NICs[index]
			if nic.IP != "" {
				prefix, parseErr := netip.ParsePrefix(nic.IP)
				if parseErr != nil {
					return Config{}, fmt.Errorf("VM %q NIC %q has invalid IP %q: %w", name, nic.Network, nic.IP, parseErr)
				}
				nic.IP = prefix.String()
			}
			if nic.MAC != "" {
				parsed, parseErr := net.ParseMAC(nic.MAC)
				if parseErr != nil || len(parsed) != 6 {
					return Config{}, fmt.Errorf("VM %q NIC %q has invalid MAC %q", name, nic.Network, nic.MAC)
				}
				if parsed[0]&1 != 0 {
					return Config{}, fmt.Errorf("VM %q NIC %q has multicast MAC %q", name, nic.Network, nic.MAC)
				}
				nic.MAC = parsed.String()
			}
		}
		if vm.WaitReady && vm.ReadyTimeout == "" {
			vm.ReadyTimeout = "30m"
		}
		for index := range vm.Publish {
			if vm.Publish[index].Protocol == "" {
				vm.Publish[index].Protocol = "tcp"
			}
		}
		sort.Slice(vm.Publish, func(i, j int) bool {
			if vm.Publish[i].Protocol != vm.Publish[j].Protocol {
				return vm.Publish[i].Protocol < vm.Publish[j].Protocol
			}
			return vm.Publish[i].HostPort < vm.Publish[j].HostPort
		})
		config.VMs[name] = vm
	}
	if err := config.Validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

// ManifestDigest returns the stable content identity recorded for an accepted
// stack manifest.
func ManifestDigest(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

func declaredStackVersion(document *yaml.Node) (string, bool, error) {
	if document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return "", false, nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return "", false, nil
	}
	for index := 0; index+1 < len(root.Content); index += 2 {
		key, value := root.Content[index], root.Content[index+1]
		if key.Value != "version" {
			continue
		}
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			return "", true, fmt.Errorf("line %d: field %q must be a string", value.Line, "version")
		}
		if !supportedFormatVersion(value.Value) {
			return "", true, fmt.Errorf("line %d: stack format version %q is unsupported; supported versions are %s", value.Line, value.Value, supportedFormatVersionsDescription())
		}
		return value.Value, true, nil
	}
	return "", false, nil
}

func supportedFormatVersion(version string) bool {
	return version == FormatVersion || version == FormatVersionV2 || version == FormatVersionV3 || version == FormatVersionV4 || version == FormatVersionV5 || version == FormatVersionV6 || version == FormatVersionV7 || version == FormatVersionV1
}

func supportedFormatVersionsDescription() string {
	return fmt.Sprintf("%q, %q, %q, %q, %q, %q, %q, and %q", FormatVersion, FormatVersionV2, FormatVersionV3, FormatVersionV4, FormatVersionV5, FormatVersionV6, FormatVersionV7, FormatVersionV1)
}

func resolvePath(base, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(base, path))
}

func rejectAliases(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return fmt.Errorf("line %d: YAML aliases and anchors are not supported", node.Line)
	}
	for _, child := range node.Content {
		if err := rejectAliases(child); err != nil {
			return err
		}
	}
	return nil
}

func validateSMBIOSMappings(document *yaml.Node) error {
	if document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(root.Content); index += 2 {
		if root.Content[index].Value != "vms" {
			continue
		}
		vms := root.Content[index+1]
		if vms.Kind != yaml.MappingNode {
			return nil
		}
		for vmIndex := 0; vmIndex+1 < len(vms.Content); vmIndex += 2 {
			name, vm := vms.Content[vmIndex].Value, vms.Content[vmIndex+1]
			if vm.Kind != yaml.MappingNode {
				continue
			}
			for fieldIndex := 0; fieldIndex+1 < len(vm.Content); fieldIndex += 2 {
				if vm.Content[fieldIndex].Value != "smbios" {
					continue
				}
				value := vm.Content[fieldIndex+1]
				if value.Tag == "!!null" || value.Kind == yaml.MappingNode && len(value.Content) == 0 {
					return fmt.Errorf("line %d: VM %q smbios must set at least one of manufacturer, product, or serial", value.Line, name)
				}
			}
		}
	}
	return nil
}

func validateNetworkMappings(document *yaml.Node) error {
	if document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(root.Content); index += 2 {
		if root.Content[index].Value != "networks" {
			continue
		}
		networks := root.Content[index+1]
		if networks.Kind != yaml.MappingNode {
			return nil
		}
		for networkIndex := 0; networkIndex+1 < len(networks.Content); networkIndex += 2 {
			name, network := networks.Content[networkIndex].Value, networks.Content[networkIndex+1]
			if network.Kind != yaml.MappingNode {
				continue
			}
			for fieldIndex := 0; fieldIndex+1 < len(network.Content); fieldIndex += 2 {
				field := network.Content[fieldIndex].Value
				if field != "link" && field != "options" {
					continue
				}
				value := network.Content[fieldIndex+1]
				if value.Kind != yaml.MappingNode {
					return fmt.Errorf("line %d: network %q %s must be a mapping", value.Line, name, field)
				}
				if field == "options" {
					for optionIndex := 0; optionIndex+1 < len(value.Content); optionIndex += 2 {
						option, setting := value.Content[optionIndex], value.Content[optionIndex+1]
						if option.Value == "forward-lldp" && (setting.Kind != yaml.ScalarNode || setting.Tag != "!!bool") {
							return fmt.Errorf("line %d: network %q option forward-lldp must be a boolean", setting.Line, name)
						}
					}
				}
			}
		}
	}
	return nil
}

func rejectCoercedStrings(node *yaml.Node) error {
	stringFields := map[string]bool{
		"name": true, "tag": true, "path": true, "size": true, "source": true, "pci_address": true,
		"build": true, "image": true, "network": true, "interface": true,
		"ip": true, "mac": true, "arch": true, "accelerator": true, "cpu_model": true, "machine_type": true, "nic_model": true, "controller": true, "manufacturer": true, "product": true, "serial": true, "firmware": true, "ready_timeout": true, "segment": true, "power_target": true,
	}
	if node.Kind == yaml.MappingNode {
		for index := 0; index+1 < len(node.Content); index += 2 {
			key, value := node.Content[index], node.Content[index+1]
			if stringFields[key.Value] && value.Kind == yaml.ScalarNode && value.Tag != "!!str" {
				return fmt.Errorf("line %d: field %q must be a string", value.Line, key.Value)
			}
			if key.Value == "protocols" && value.Kind == yaml.SequenceNode {
				for _, protocol := range value.Content {
					if protocol.Kind != yaml.ScalarNode || protocol.Tag != "!!str" {
						return fmt.Errorf("line %d: netboot protocols must be strings", protocol.Line)
					}
				}
			}
			if key.Value == "depends_on" && value.Kind == yaml.SequenceNode {
				for _, dependency := range value.Content {
					if dependency.Kind != yaml.ScalarNode || dependency.Tag != "!!str" {
						return fmt.Errorf("line %d: depends_on entries must be strings", dependency.Line)
					}
				}
			}
			if key.Value == "parameters" {
				if value.Kind != yaml.MappingNode {
					return fmt.Errorf("line %d: device parameters must be a string mapping", value.Line)
				}
				for i := 0; i+1 < len(value.Content); i += 2 {
					k, v := value.Content[i], value.Content[i+1]
					if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Value == "" || v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
						return fmt.Errorf("line %d: device parameters require nonempty string keys and string values", k.Line)
					}
				}
				continue
			}
			if key.Value == "args" && value.Kind == yaml.MappingNode {
				for argumentIndex := 0; argumentIndex+1 < len(value.Content); argumentIndex += 2 {
					argumentName, argumentValue := value.Content[argumentIndex], value.Content[argumentIndex+1]
					if argumentName.Kind != yaml.ScalarNode || argumentName.Tag != "!!str" {
						return fmt.Errorf("line %d: image build argument names must be strings", argumentName.Line)
					}
					if argumentValue.Kind != yaml.ScalarNode || argumentValue.Tag != "!!str" {
						return fmt.Errorf("line %d: image build argument %q must be a string", argumentValue.Line, argumentName.Value)
					}
				}
			}
			if key.Value == "env" && value.Kind == yaml.MappingNode {
				for envIndex := 0; envIndex+1 < len(value.Content); envIndex += 2 {
					envKey, envValue := value.Content[envIndex], value.Content[envIndex+1]
					if envKey.Kind != yaml.ScalarNode || envKey.Tag != "!!str" {
						return fmt.Errorf("line %d: env names must be strings", envKey.Line)
					}
					if envValue.Kind != yaml.MappingNode {
						return fmt.Errorf("line %d: env value for %q must be a value/valueFrom mapping", envValue.Line, envKey.Value)
					}
					if envValue.Kind == yaml.MappingNode {
						for fieldIndex := 0; fieldIndex+1 < len(envValue.Content); fieldIndex += 2 {
							field, fieldValue := envValue.Content[fieldIndex], envValue.Content[fieldIndex+1]
							if field.Value == "value" && (fieldValue.Kind != yaml.ScalarNode || fieldValue.Tag != "!!str") {
								return fmt.Errorf("line %d: env value for %q must be a string", fieldValue.Line, envKey.Value)
							}
							if field.Value == "valueFrom" && fieldValue.Kind == yaml.MappingNode {
								for sourceIndex := 0; sourceIndex+1 < len(fieldValue.Content); sourceIndex += 2 {
									source, sourceValue := fieldValue.Content[sourceIndex], fieldValue.Content[sourceIndex+1]
									if source.Value == "env" && (sourceValue.Kind != yaml.ScalarNode || sourceValue.Tag != "!!str") {
										return fmt.Errorf("line %d: valueFrom.env for %q must be a string", sourceValue.Line, envKey.Value)
									}
								}
							}
						}
					}
				}
			}
		}
	}
	for _, child := range node.Content {
		if err := rejectCoercedStrings(child); err != nil {
			return err
		}
	}
	return nil
}

func rejectRemovedNICCapacity(document *yaml.Node) error {
	if document.Kind != yaml.DocumentNode || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "vms" {
			continue
		}
		vms := root.Content[i+1]
		for j := 0; j+1 < len(vms.Content); j += 2 {
			vm := vms.Content[j+1]
			for k := 0; k+1 < len(vm.Content); k += 2 {
				if vm.Content[k].Value == "max_nic_slots" {
					return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "max_nic_slots has been removed", Fields: []diagnostic.Field{{Label: "machine", Value: vms.Content[j].Value}}, Hint: "remove max_nic_slots; NIC capacity is determined by the PCI topology"}
				}
			}
		}
	}
	return nil
}
