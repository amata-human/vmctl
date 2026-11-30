// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package acceleration defines the caller-selected QEMU acceleration policy.
package acceleration

import (
	"errors"
	"fmt"
	"strings"
)

type Policy string

const (
	Auto Policy = "auto"
	KVM  Policy = "kvm"
	TCG  Policy = "tcg"
)

var ErrInvalidPolicy = errors.New("invalid accelerator policy")

type PolicyError struct {
	Received string
}

func (e *PolicyError) Error() string {
	return fmt.Sprintf("%v: %s", ErrInvalidPolicy, e.Received)
}

func (e *PolicyError) Unwrap() error { return ErrInvalidPolicy }

func Parse(value string) (Policy, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		return Auto, nil
	}
	policy := Policy(normalized)
	switch policy {
	case Auto, KVM, TCG:
		return policy, nil
	default:
		return "", &PolicyError{Received: value}
	}
}
