// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func acceleratorPolicy(value string) (acceleration.Policy, error) {
	policy, err := acceleration.Parse(value)
	if err != nil {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine accelerator policy is invalid",
			Fields: []diagnostic.Field{
				{Label: "received accelerator", Value: value},
				{Label: "supported accelerators", Value: "auto, kvm, tcg"},
			},
			Cause: err,
		}
	}
	return policy, nil
}
