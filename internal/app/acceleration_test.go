// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestAcceleratorPolicyRejectsInvalidValue(t *testing.T) {
	_, err := acceleratorPolicy("hvf")
	want := "machine accelerator policy is invalid\n" +
		"  received accelerator: hvf\n" +
		"  supported accelerators: auto, kvm, tcg\n" +
		"  system error: invalid accelerator policy: hvf"
	if err == nil || err.Error() != want {
		t.Fatalf("acceleratorPolicy() error = %q, want %q", err, want)
	}
}

func TestMachineStartRejectsInvalidAcceleratorBeforeMutation(t *testing.T) {
	started := false
	service := NewMachineService(MachineServiceConfig{
		StartResolved: func(context.Context, string, ...backend.StartOptions) (domain.Machine, error) {
			started = true
			return domain.Machine{}, nil
		},
	})
	_, err := service.Start(t.Context(), StartMachineRequest{Target: "node", Accelerator: "hvf"})
	if err == nil || started {
		t.Fatalf("Start() error/started = %v/%t", err, started)
	}
}
