// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

func (c *Live) ResolveMachineType(ctx context.Context, arch, requested, directory string) (string, error) {
	host := c.HostArchitecture
	if host == "" {
		host = runtime.GOARCH
	}
	name, isa, err := systemEmulator(arch, host)
	if err != nil {
		return "", err
	}
	if requested == "" {
		if isa == "aarch64" {
			requested = "virt"
		} else {
			requested = "q35"
		}
	}
	output := c.VersionOutput
	if output == nil {
		output = subprocess.Output
	}
	data, err := output(ctx, subprocess.Spec{Operation: "inspect QEMU machine types", Executable: filepath.Join(directory, "bin", name), Arguments: []string{"-machine", "help"}})
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU machine types cannot be inspected", Cause: err}
	}
	return resolveMachineType(requested, string(data))
}

func resolveMachineType(requested, listing string) (string, error) {
	name, options, hasOptions := strings.Cut(requested, ",")
	types := map[string]string{}
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.TrimSpace(line) == "Supported machines are:" {
			continue
		}
		target := fields[0]
		if _, alias, ok := strings.Cut(line, "(alias of "); ok {
			var closed bool
			target, _, closed = strings.Cut(alias, ")")
			if !closed || len(strings.Fields(target)) != 1 {
				return "", invalidMachineListing(fields[0], "alias target is malformed")
			}
		}
		if _, exists := types[fields[0]]; exists {
			return "", invalidMachineListing(fields[0], "machine type is repeated")
		}
		types[fields[0]] = target
	}
	choices := make([]string, 0, len(types))
	for name := range types {
		choices = append(choices, name)
	}
	sort.Strings(choices)
	if _, exists := types[name]; !exists {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "QEMU machine type is unavailable", Fields: []diagnostic.Field{{Label: "machine type", Value: requested}, {Label: "available machine types", Value: strings.Join(choices, ", ")}}, Hint: "choose a machine type supported by the selected QEMU runtime"}
	}
	resolved := name
	visited := map[string]bool{}
	for {
		target, exists := types[resolved]
		if !exists {
			return "", invalidMachineListing(name, "alias target is not advertised")
		}
		if target == resolved {
			break
		}
		if visited[resolved] {
			return "", invalidMachineListing(name, "aliases contain a cycle")
		}
		visited[resolved] = true
		resolved = target
	}
	if hasOptions {
		resolved += "," + options
	}
	return resolved, nil
}

func invalidMachineListing(machine, problem string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU machine type listing is invalid", Fields: []diagnostic.Field{{Label: "machine type", Value: machine}, {Label: "problem", Value: problem}}}
}
