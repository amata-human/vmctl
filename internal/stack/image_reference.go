// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/registryhost"
	"github.com/google/go-containerregistry/pkg/name"
)

// HasExplicitImageReference reports whether the VM image was named explicitly.
// Format 0.7 inferred build names are always local, including when the stack
// name happens to resemble a registry hostname.
func (vm VMConfig) HasExplicitImageReference() bool {
	return !vm.imageInferred
}

// RegistryImageReference classifies a format 0.7 VM image without applying a
// default registry. Local catalog names and image hashes return (nil, false,
// nil). An explicit registry reference returns its canonical name, including
// the default tag; malformed registry references are never treated as local.
// Build outputs must use a tag rather than an immutable registry digest.
func RegistryImageReference(raw string, build bool) (name.Reference, bool, error) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\x00") {
		return nil, false, invalidRegistryImageReference(raw, errors.New("image reference is empty or contains whitespace or a NUL byte"))
	}
	if strings.Contains(raw, "://") {
		return nil, false, invalidRegistryImageReference(raw, errors.New("image reference must not include a URL scheme"))
	}
	slash := strings.IndexByte(raw, '/')
	if slash < 0 {
		return nil, false, nil
	}
	host := raw[:slash]
	explicit, err := registryhost.Explicit(host)
	if err != nil {
		return nil, false, invalidRegistryImageReference(raw, err)
	}
	if !explicit && !strings.ContainsAny(host, ":[]") {
		return nil, false, nil
	}
	reference, err := ociregistry.ParseReference(raw, false)
	if err != nil {
		return nil, false, invalidRegistryImageReference(raw, err)
	}
	if _, digest := reference.(name.Digest); build && digest {
		return nil, true, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "stack image build output must use a tag",
			Fields: []diagnostic.Field{{Label: "image reference", Value: raw}},
			Hint:   "use a registry tag for image.tag; digest references are supported only for image-only VMs",
		}
	}
	return reference, true, nil
}

func invalidRegistryImageReference(raw string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "stack image reference is invalid",
		Fields: []diagnostic.Field{{Label: "image reference", Value: raw}},
		Cause:  cause,
	}
}
