// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func TestPowerBindingsAuthorizeCIDAndCascadeWithMachines(t *testing.T) {
	store := MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "bmc-id", Name: "bmc", VsockCID: 42, State: domain.MachineRunning},
		{ID: "target-id", Name: "target", State: domain.MachineStopped},
		{ID: "other-bmc-id", Name: "other-bmc", VsockCID: 43, State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	if err := store.ConfigurePowerBinding(t.Context(), "bmc-id", "target-id", now); err != nil {
		t.Fatal(err)
	}
	binding, err := store.PowerBindingForCID(t.Context(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if binding.BMCMachineID != "bmc-id" || binding.TargetMachineID != "target-id" || !binding.CreatedAt.Equal(now) {
		t.Fatalf("binding = %#v", binding)
	}
	if err := store.ConfigurePowerBinding(t.Context(), "other-bmc-id", "target-id", now); !errors.Is(err, ErrPowerBindingExists) {
		t.Fatalf("duplicate target error = %v", err)
	}
	if _, err := store.Remove(t.Context(), "target-id"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PowerBindingForCID(t.Context(), 42); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("binding survived target removal: %v", err)
	}
}
