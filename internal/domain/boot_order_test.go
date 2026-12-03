// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestInvalidDefaultBootOrderDiagnostic(t *testing.T) {
	err := ValidateBootOrder("tenant-host", []string{"network", "media"})
	want := "default boot order is invalid\n  machine: tenant-host\n  boot order: network, media\n  hint: list network and disk exactly once using {source: ...} entries, or omit boot_order to preserve the existing boot policy"
	var problem *diagnostic.Error
	if !errors.As(err, &problem) || problem.Code != diagnostic.CodeInvalidInput || err.Error() != want {
		t.Fatalf("error=%v; want %q", err, want)
	}
}
