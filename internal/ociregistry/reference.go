// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"errors"
	"fmt"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/registryhost"
	"github.com/google/go-containerregistry/pkg/name"
)

const defaultImageTag = "latest"

// ErrRegistryRequired indicates that a name has neither an explicit registry
// host nor a configured default registry.
var ErrRegistryRequired = errors.New("registry reference must include an explicit registry host")

func InvalidReferenceError(command, received string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "registry reference is invalid",
		Fields: []diagnostic.Field{
			{Label: "command", Value: command}, {Label: "received reference", Value: received},
			{Label: "problem", Value: cause.Error()},
		},
		Cause: cause,
	}
}

func ParseReference(raw string, push bool) (name.Reference, error) {
	return parseReference(raw, push, "")
}

func ParseReferenceWithDefaultRegistry(raw string, push bool, defaultRegistry string) (name.Reference, error) {
	return parseReference(raw, push, defaultRegistry)
}

func parseReference(raw string, push bool, defaultRegistry string) (name.Reference, error) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, fmt.Errorf("registry reference is empty or contains whitespace")
	}
	host := ""
	slash := strings.IndexByte(raw, '/')
	if slash >= 1 {
		candidate := raw[:slash]
		explicit, err := registryhost.Explicit(candidate)
		if err != nil {
			return nil, err
		}
		if explicit {
			host = candidate
		}
	}
	if host == "" {
		if defaultRegistry == "" {
			return nil, ErrRegistryRequired
		}
		registry, err := registryhost.Parse(defaultRegistry)
		if err != nil {
			return nil, fmt.Errorf("default registry is invalid: %w", err)
		}
		host = registry.Name()
		raw = host + "/" + raw
	}
	last := raw[strings.LastIndexByte(raw, '/')+1:]
	hasDigest := strings.Contains(last, "@") || strings.Contains(raw, "@")
	hasTag := strings.LastIndexByte(last, ':') > strings.LastIndexByte(last, ']')
	if push && hasDigest {
		return nil, fmt.Errorf("push reference must use a tag, not a digest")
	}
	if !hasTag && !hasDigest {
		raw += ":" + defaultImageTag
	}
	options := []name.Option{name.StrictValidation}
	loopback, err := registryhost.Loopback(host)
	if err != nil {
		return nil, err
	}
	if loopback {
		options = append(options, name.Insecure)
	}
	reference, err := name.ParseReference(raw, options...)
	if err != nil {
		return nil, fmt.Errorf("parse registry reference: %w", err)
	}
	return reference, nil
}

func ParseRegistry(raw string) (name.Registry, error) {
	return registryhost.Parse(raw)
}

func LocalName(reference name.Reference) string {
	repository := reference.Context().RepositoryStr()
	if index := strings.LastIndexByte(repository, '/'); index >= 0 {
		return repository[index+1:]
	}
	return repository
}
