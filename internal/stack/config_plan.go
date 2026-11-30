// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"sort"
)

func (c Config) ImageBuilds() map[string]ImageBuildDefinition {
	result := make(map[string]ImageBuildDefinition)
	if c.Version == "" || c.Version == FormatVersion {
		for tag, image := range c.Images {
			result[tag] = ImageBuildDefinition{Tag: tag, Path: image.Build}
		}
		return result
	}
	for _, vm := range c.VMs {
		if vm.ImageBuild == nil {
			continue
		}
		arguments := make(map[string]string, len(vm.ImageBuild.Args))
		for name, value := range vm.ImageBuild.Args {
			arguments[name] = value
		}
		result[vm.Image] = ImageBuildDefinition{Tag: vm.Image, Path: vm.ImageBuild.Path, Arguments: arguments}
	}
	return result
}

func (c Config) VMOrder() ([]string, error) {
	remaining := make(map[string]int, len(c.VMs))
	children := make(map[string][]string, len(c.VMs))
	for name, vm := range c.VMs {
		dependencies := vmDependencies(vm)
		remaining[name] = len(dependencies)
		for _, dependency := range dependencies {
			children[dependency] = append(children[dependency], name)
		}
	}
	var ready []string
	for name, count := range remaining {
		if count == 0 {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)
	var order []string
	for len(ready) > 0 {
		name := ready[0]
		ready = ready[1:]
		order = append(order, name)
		for _, child := range children[name] {
			remaining[child]--
			if remaining[child] == 0 {
				ready = append(ready, child)
				sort.Strings(ready)
			}
		}
	}
	if len(order) != len(c.VMs) {
		return nil, errors.New("VM dependency graph contains a cycle")
	}
	return order, nil
}

func vmDependencies(vm VMConfig) []string {
	dependencies := make([]string, 0, len(vm.DependsOn)+1)
	seen := make(map[string]struct{}, len(vm.DependsOn)+1)
	for _, dependency := range vm.DependsOn {
		if _, exists := seen[dependency]; exists {
			continue
		}
		seen[dependency] = struct{}{}
		dependencies = append(dependencies, dependency)
	}
	if vm.PowerTarget != "" {
		if _, exists := seen[vm.PowerTarget]; !exists {
			dependencies = append(dependencies, vm.PowerTarget)
		}
	}
	return dependencies
}

func (c Config) ImageFor(vm VMConfig) string {
	return vm.Image
}

func VolumeName(stackName, localName string) string {
	return stackName + "/" + localName
}

func SortedKeys[V any](items map[string]V) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
