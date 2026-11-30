// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package architecture owns the canonical guest ISA names understood by vm.
package architecture

import (
	"errors"
	"fmt"
	"strings"
)

const (
	X86_64  = "x86_64"
	AArch64 = "aarch64"
)

var ErrUnsupported = errors.New("unsupported machine architecture")

type UnsupportedError struct {
	Architecture string
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%v: %s", ErrUnsupported, e.Architecture)
}

func (e *UnsupportedError) Unwrap() error { return ErrUnsupported }

// Resolve returns the canonical requested guest architecture. An empty value
// and "host" select the host ISA.
func Resolve(requested, host string) (string, error) {
	selection, err := Selection(requested)
	if err != nil {
		return "", err
	}
	if selection == "" || selection == "host" {
		return Canonical(host)
	}
	return selection, nil
}

// Selection normalizes a user selection while retaining the dynamic host
// selector. An empty selection remains empty for optional configuration.
func Selection(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "host" {
		return value, nil
	}
	return Canonical(value)
}

// Canonical normalizes the supported QEMU and Go architecture aliases.
func Canonical(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "x86", X86_64, "amd64":
		return X86_64, nil
	case "aarch", AArch64, "arm64":
		return AArch64, nil
	default:
		return "", &UnsupportedError{Architecture: value}
	}
}

// GOARCH returns the Go architecture name corresponding to a supported ISA.
func GOARCH(value string) (string, error) {
	canonical, err := Canonical(value)
	if err != nil {
		return "", err
	}
	if canonical == AArch64 {
		return "arm64", nil
	}
	return "amd64", nil
}
