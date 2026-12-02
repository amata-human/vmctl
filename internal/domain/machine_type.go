// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package domain

import "strings"

// MachineTypeFamily identifies platform capabilities without changing the machine
// name or options passed to QEMU.
func MachineTypeFamily(machineType string) string {
	name, _, _ := strings.Cut(machineType, ",")
	if strings.HasPrefix(name, "pc-q35-") {
		return "q35"
	}
	if strings.HasPrefix(name, "virt-") {
		return "virt"
	}
	return name
}

// SupportsNativePCI reports whether vmctl can attach native PCI functions to
// this guest platform. An omitted machine uses the architecture's default.
func SupportsNativePCI(arch, machineType string) bool {
	family := MachineTypeFamily(machineType)
	return (arch == "x86_64" && (family == "" || family == "q35")) ||
		(arch == "aarch64" && (family == "" || family == "virt"))
}

func IsQ35(machineType string) bool {
	family := MachineTypeFamily(machineType)
	return family == "" || family == "q35"
}

// MachineTypeMatches treats a desired alias as the already-pinned family,
// without concealing explicit requests for a different hardware version.
func MachineTypeMatches(desired, saved, arch string) bool {
	if desired == saved {
		return true
	}
	want, options, _ := strings.Cut(desired, ",")
	actual, actualOptions, _ := strings.Cut(saved, ",")
	if options != actualOptions {
		return false
	}
	if want == "" {
		if arch == "aarch64" || arch == "arm64" {
			want = "virt"
		} else {
			want = "q35"
		}
	}
	return want == "q35" && strings.HasPrefix(actual, "pc-q35-") || want == "virt" && strings.HasPrefix(actual, "virt-")
}
