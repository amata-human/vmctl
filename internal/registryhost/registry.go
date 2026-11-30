// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package registryhost validates explicit OCI registry hosts shared by daemon
// configuration and registry operations.
package registryhost

import (
	"fmt"
	"net"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

func Parse(raw string) (name.Registry, error) {
	if raw == "" || strings.ContainsAny(raw, "/ \t\r\n") {
		return name.Registry{}, fmt.Errorf("registry host is invalid")
	}
	explicit, err := Explicit(raw)
	if err != nil {
		return name.Registry{}, err
	}
	if !explicit {
		return name.Registry{}, fmt.Errorf("registry host is invalid")
	}
	options := []name.Option{name.StrictValidation}
	loopback, err := Loopback(raw)
	if err != nil {
		return name.Registry{}, err
	}
	if loopback {
		options = append(options, name.Insecure)
	}
	registry, err := name.NewRegistry(raw, options...)
	if err != nil {
		return name.Registry{}, fmt.Errorf("parse registry host: %w", err)
	}
	return registry, nil
}

func Explicit(host string) (bool, error) {
	hostname, err := Hostname(host)
	if err != nil {
		return false, err
	}
	return hostname == "localhost" || net.ParseIP(hostname) != nil || strings.Contains(hostname, "."), nil
}

func Loopback(host string) (bool, error) {
	hostname, err := Hostname(host)
	if err != nil {
		return false, err
	}
	if hostname == "localhost" {
		return true, nil
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback(), nil
}

func Hostname(host string) (string, error) {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		hostname := host[1 : len(host)-1]
		if net.ParseIP(hostname) != nil {
			return hostname, nil
		}
	}
	if net.ParseIP(host) != nil || !strings.ContainsRune(host, ':') {
		return host, nil
	}
	hostname, _, err := net.SplitHostPort(host)
	if err != nil {
		return "", fmt.Errorf("parse registry host %q: %w", host, err)
	}
	return strings.Trim(hostname, "[]"), nil
}
