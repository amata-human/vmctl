// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/guestenv"
	vmprobe "github.com/NVIDIA/vmctl/internal/probe"
	"gopkg.in/yaml.v3"
)

var yamlLine = regexp.MustCompile(`\bline ([0-9]+)\b`)

func (vm *VMConfig) UnmarshalYAML(node *yaml.Node) error {
	for i := 0; i+1 < len(node.Content); i += 2 {
		switch node.Content[i].Value {
		case "boot_order":
			value := node.Content[i+1]
			if value.Kind != yaml.SequenceNode {
				return fmt.Errorf("line %d: boot_order must be a list of source mappings", value.Line)
			}
			for _, entry := range value.Content {
				if entry.Kind != yaml.MappingNode {
					return fmt.Errorf("line %d: boot_order entries must be mappings with a source", entry.Line)
				}
				for j := 0; j+1 < len(entry.Content); j += 2 {
					source := entry.Content[j+1]
					if entry.Content[j].Value == "source" && (source.Kind != yaml.ScalarNode || source.Tag != "!!str") {
						return fmt.Errorf("line %d: boot_order source must be a string", source.Line)
					}
				}
			}
		case "board":
			board := node.Content[i+1]
			if board.Kind != yaml.MappingNode {
				return fmt.Errorf("line %d: board must be a mapping", board.Line)
			}
			for j := 0; j < len(board.Content); j += 2 {
				if board.Content[j].Value == "options" {
					opts := board.Content[j+1]
					if opts.Kind != yaml.MappingNode {
						return fmt.Errorf("line %d: board.options must be a mapping", opts.Line)
					}
					for _, entry := range opts.Content {
						if entry.Tag != "!!str" {
							return fmt.Errorf("line %d: board.options keys and values must be strings", entry.Line)
						}
					}
				}
			}
		case "disk":
			if value := node.Content[i+1]; value.Kind != yaml.MappingNode {
				return fmt.Errorf("line %d: disk must be an attachment mapping", value.Line)
			}
		case "hugetlb_backed":
			value := node.Content[i+1]
			if value.Kind != yaml.ScalarNode || value.Tag != "!!bool" {
				return fmt.Errorf("line %d: hugetlb_backed must be a boolean", value.Line)
			}
		case "memory_merge":
			value := node.Content[i+1]
			if value.Kind != yaml.ScalarNode || value.Tag != "!!bool" {
				return fmt.Errorf("line %d: memory_merge must be a boolean", value.Line)
			}
		case "tpm":
			if value := node.Content[i+1]; value.Kind != yaml.MappingNode {
				return fmt.Errorf("line %d: tpm must be a mapping; use tpm: {} to attach a TPM and omit tpm for none", value.Line)
			}
		}
	}
	type plainVMConfig VMConfig
	type wire struct {
		plainVMConfig `yaml:",inline"`
		Image         yaml.Node  `yaml:"image"`
		Firmware      yaml.Node  `yaml:"firmware"`
		Disk          DiskConfig `yaml:"disk,omitempty"`
		Volumes       yaml.Node  `yaml:"volumes"`
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var decoded wire
	if err := decoder.Decode(&decoded); err != nil {
		message := strings.ReplaceAll(err.Error(), "stack.wire", "stack.VMConfig")
		return errors.New(offsetYAMLLines(message, node.Line-1))
	}
	result := VMConfig(decoded.plainVMConfig)
	result.Disk = decoded.Disk
	if err := result.decodeVolumes(&decoded.Volumes); err != nil {
		return &yamlLineOffsetError{cause: err, offset: node.Line - 1}
	}
	if result.volumesMapping {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "disk" {
				for j := 0; j+1 < len(decoded.Volumes.Content); j += 2 {
					if decoded.Volumes.Content[j].Value == "default" {
						return fmt.Errorf("line %d: disk and volumes.default cannot both configure the primary attachment", node.Content[i].Line)
					}
				}
			}
		}
	}
	switch decoded.Image.Kind {
	case 0:
	case yaml.ScalarNode:
		if decoded.Image.Tag != "!!str" {
			return fmt.Errorf("line %d: field %q must be a string or build mapping", decoded.Image.Line, "image")
		}
		result.Image = decoded.Image.Value
	case yaml.MappingNode:
		result.imageObject = true
		for index := 0; index+1 < len(decoded.Image.Content); index += 2 {
			if decoded.Image.Content[index].Value == "tag" {
				result.imageTagSet = true
				break
			}
		}
		imageData, err := yaml.Marshal(&decoded.Image)
		if err != nil {
			return err
		}
		imageDecoder := yaml.NewDecoder(bytes.NewReader(imageData))
		imageDecoder.KnownFields(true)
		var image vmImageObject
		if err := imageDecoder.Decode(&image); err != nil {
			return errors.New(offsetYAMLLines(err.Error(), decoded.Image.Line-1))
		}
		result.Image = image.Tag
		result.ImageBuild = image.Build
	default:
		return fmt.Errorf("line %d: field %q must be a string or build mapping", decoded.Image.Line, "image")
	}
	switch decoded.Firmware.Kind {
	case 0:
	case yaml.ScalarNode:
		if decoded.Firmware.Tag != "!!str" {
			return fmt.Errorf("line %d: firmware must be a path or image mapping", decoded.Firmware.Line)
		}
		result.Firmware = decoded.Firmware.Value
	case yaml.MappingNode:
		if len(decoded.Firmware.Content) != 2 || decoded.Firmware.Content[0].Value != "image" || decoded.Firmware.Content[1].Tag != "!!str" || strings.TrimSpace(decoded.Firmware.Content[1].Value) == "" {
			return fmt.Errorf("line %d: firmware mapping requires exactly one nonempty image string", decoded.Firmware.Line)
		}
		result.FirmwareImage = &FirmwareImageConfig{Image: decoded.Firmware.Content[1].Value}
	default:
		return fmt.Errorf("line %d: firmware must be a path or image mapping", decoded.Firmware.Line)
	}
	*vm = result
	return nil
}

// yamlLineOffsetError adjusts the human location without losing the parser error.
type yamlLineOffsetError struct {
	cause  error
	offset int
}

func (err *yamlLineOffsetError) Error() string {
	return offsetYAMLLines(err.cause.Error(), err.offset)
}

func (err *yamlLineOffsetError) Unwrap() error { return err.cause }

func offsetYAMLLines(message string, offset int) string {
	if offset == 0 {
		return message
	}
	return yamlLine.ReplaceAllStringFunc(message, func(match string) string {
		parts := strings.Split(match, " ")
		line, err := strconv.Atoi(parts[1])
		if err != nil {
			return match
		}
		return "line " + strconv.Itoa(line+offset)
	})
}

func (vm VMConfig) MarshalYAML() (any, error) {
	type plainVMConfig VMConfig
	type wire struct {
		plainVMConfig `yaml:",inline"`
		Image         any         `yaml:"image,omitempty"`
		Firmware      any         `yaml:"firmware,omitempty"`
		Disk          *DiskConfig `yaml:"disk,omitempty"`
		Volumes       any         `yaml:"volumes,omitempty"`
	}
	image := any(vm.Image)
	if vm.imageObject || vm.ImageBuild != nil {
		tag := vm.Image
		if vm.imageInferred {
			// Format 0.7 inferred names remain local even when the stack name
			// resembles a registry host. Preserve that meaning on reload.
			tag = ""
		}
		image = vmImageObject{Tag: tag, Build: vm.ImageBuild}
	}
	firmware := any(vm.Firmware)
	if vm.FirmwareImage != nil {
		firmware = vm.FirmwareImage
	}
	result := wire{plainVMConfig: plainVMConfig(vm), Image: image, Firmware: firmware, Volumes: vm.marshalVolumes()}
	if !vm.volumesMapping && len(vm.Volumes) != 0 && vm.Disk.Controller != "" {
		// Keep legacy ordered lists readable without changing their attachment order.
		result.Disk = &vm.Disk
	}
	if vm.NICs != nil && len(vm.NICs) == 0 {
		// Preserve an explicit empty list: omitting it would restore the
		// default NIC when a format 0.6 or later normalized file is loaded again.
		var node yaml.Node
		if err := node.Encode(result); err != nil {
			return nil, err
		}
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "nics"},
			&yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"})
		return &node, nil
	}
	return result, nil
}

func (v *EnvValue) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("environment value must be a value/valueFrom mapping")
	}
	type wire EnvValue
	data, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var decoded wire
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	*v = EnvValue(decoded)
	if (v.Value == nil) == (v.ValueFrom == nil) {
		return errors.New("environment value must set exactly one of value or valueFrom")
	}
	if v.ValueFrom != nil && strings.TrimSpace(v.ValueFrom.Env) == "" {
		return errors.New("environment valueFrom.env must not be empty")
	}
	return nil
}

func (v EnvValue) MarshalYAML() (any, error) {
	type wire EnvValue
	return wire(v), nil
}

func (vm VMConfig) ResolveEnv(lookup func(string) (string, bool)) (map[string]string, error) {
	resolved := make(map[string]string, len(vm.Env))
	for name, configured := range vm.Env {
		if configured.Value != nil {
			resolved[name] = *configured.Value
			continue
		}
		if configured.ValueFrom == nil {
			return nil, fmt.Errorf("env %q must set exactly one of value or valueFrom", name)
		}
		value, ok := lookup(configured.ValueFrom.Env)
		if !ok {
			return nil, &MissingEnvironmentError{Guest: name, Host: configured.ValueFrom.Env}
		}
		resolved[name] = value
	}
	if err := guestenv.Validate(resolved); err != nil {
		return nil, err
	}
	return resolved, nil
}

func (c *ProbeConfig) UnmarshalYAML(node *yaml.Node) error {
	data, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	c.Override, err = vmprobe.DecodeOverride(data)
	return err
}

func (c ProbeConfig) MarshalYAML() (any, error) {
	if c.Override == nil {
		return nil, nil
	}
	result := map[string]any{"version": c.Override.Version}
	if c.Override.ReadinessDisabled {
		result["readiness"] = "disabled"
	} else if c.Override.Readiness != nil {
		result["readiness"] = c.Override.Readiness
	}
	if c.Override.HealthDisabled {
		result["health"] = "disabled"
	} else if c.Override.Health != nil {
		result["health"] = c.Override.Health
	}
	return result, nil
}

func Marshal(config Config) ([]byte, error) {
	if config.Version == FormatVersionV1 {
		return marshalV1(config)
	}
	if config.Version != "" && !supportedFormatVersion(config.Version) {
		return nil, fmt.Errorf("stack format version %q is unsupported; supported versions are %s", config.Version, supportedFormatVersionsDescription())
	}
	if config.Version == "" {
		config.Version = FormatVersion
	}
	config.Source = ""
	return yaml.Marshal(config)
}

// decodeDiskAttachment preserves strict fields and rejects coerced or empty
// controller values while allowing an omitted controller to retain virtio.
func decodeDiskAttachment(node *yaml.Node, destination any) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: disk attachment must be a mapping", node.Line)
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == "controller" {
			value := node.Content[i+1]
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || value.Value == "" {
				return fmt.Errorf("line %d: controller must be a nonempty string", value.Line)
			}
		}
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	return decoder.Decode(destination)
}

func (disk *DiskConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain DiskConfig
	return decodeDiskAttachment(node, (*plain)(disk))
}

func (volume *VMVolumeConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain VMVolumeConfig
	return decodeDiskAttachment(node, (*plain)(volume))
}
