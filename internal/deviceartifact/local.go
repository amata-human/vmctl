// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceartifact

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/NVIDIA/vmctl/internal/domain"
)

// BaselineGlibc is recorded for libraries without versioned glibc imports.
const BaselineGlibc = "2.17"

// DecodeDescriptor accepts exactly one valid ABI 2 device descriptor, as
// written by native.WriteDescriptor from the device's registered setup.
func DecodeDescriptor(data []byte) (domain.DeviceDescriptor, error) {
	var d domain.DeviceDescriptor
	if len(data) == 0 || len(data) > MaxConfigSize {
		return d, Invalid("generated device interface is empty or exceeds the supported size", nil)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&d); err != nil {
		return d, Invalid("generated device interface is invalid", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return d, Invalid("generated device interface has trailing data", err)
	}
	return d, ValidateDescriptor(d)
}

// MinimumGlibc reports the newest GLIBC symbol version the library requires.
func MinimumGlibc(library []byte) (string, error) {
	f, err := elf.NewFile(bytes.NewReader(library))
	if err != nil {
		return "", Invalid("device library is not a valid ELF shared library", err)
	}
	needs, err := f.DynamicVersionNeeds()
	if err != nil && !errors.Is(err, elf.ErrNoSymbols) {
		return "", Invalid("device library version requirements cannot be read", err)
	}
	minimum := BaselineGlibc
	for _, need := range needs {
		for _, dep := range need.Needs {
			if version, ok := strings.CutPrefix(dep.Dep, "GLIBC_"); ok && libcVersion.MatchString(version) && newerVersion(version, minimum) {
				minimum = version
			}
		}
	}
	return minimum, nil
}

// newerVersion compares dotted decimal versions accepted by libcVersion.
func newerVersion(a, b string) bool {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(left), len(right)) {
		x, y := "", ""
		if i < len(left) {
			x = strings.TrimLeft(left[i], "0")
		}
		if i < len(right) {
			y = strings.TrimLeft(right[i], "0")
		}
		if len(x) != len(y) {
			return len(x) > len(y)
		}
		if x != y {
			return x > y
		}
	}
	return false
}
