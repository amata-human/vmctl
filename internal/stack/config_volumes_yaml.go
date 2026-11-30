// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// decodeVolumes lowers the reserved primary attachment and named attachments
// into their existing runtime representations. Legacy lists retain their order;
// mapping entries are sorted by binding name, independent of YAML key order.
func (vm *VMConfig) decodeVolumes(node *yaml.Node) error {
	if node.Kind == 0 || node.Tag == "!!null" {
		return nil
	}
	if node.Kind == yaml.SequenceNode {
		return node.Decode(&vm.Volumes)
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: volumes must be an attachment mapping or legacy list", node.Line)
	}
	vm.volumesMapping = true
	seen := make(map[string]bool)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Tag != "!!str" || strings.TrimSpace(key.Value) == "" || strings.Contains(key.Value, "/") {
			return fmt.Errorf("line %d: volume attachment name must be a non-empty local string without '/'", key.Line)
		}
		if seen[key.Value] {
			return fmt.Errorf("line %d: duplicate volume attachment %q", key.Line, key.Value)
		}
		seen[key.Value] = true
		if key.Value == "default" {
			// DiskConfig deliberately accepts only controller: the backing disk
			// still comes from image, and the primary disk stays writable.
			if err := decodeDiskAttachment(value, &vm.Disk); err != nil {
				return err
			}
			continue
		}
		var attachment VMVolumeConfig
		if err := decodeDiskAttachment(value, &attachment); err != nil {
			return err
		}
		attachment.attachmentName = key.Value
		vm.Volumes = append(vm.Volumes, attachment)
	}
	sort.Slice(vm.Volumes, func(i, j int) bool {
		return vm.Volumes[i].attachmentName < vm.Volumes[j].attachmentName
	})
	return nil
}

func (vm VMConfig) marshalVolumes() any {
	if !vm.volumesMapping && len(vm.Volumes) != 0 {
		return vm.Volumes
	}
	if len(vm.Volumes) == 0 && vm.Disk.Controller == "" {
		return nil
	}
	attachments := make(map[string]any, len(vm.Volumes)+1)
	if vm.Disk.Controller != "" {
		attachments["default"] = vm.Disk
	}
	for _, attachment := range vm.Volumes {
		attachments[attachment.attachmentName] = attachment
	}
	return attachments
}
