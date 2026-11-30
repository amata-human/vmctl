// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func ValidName(name string) bool { return deviceartifact.ValidName(name) }

func failure(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Cause: cause}
}

func unavailable(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Cause: cause}
}
