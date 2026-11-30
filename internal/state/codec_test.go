// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"database/sql"
	"testing"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDecodeAcceleratorDefaultsMissingValuesToAuto(t *testing.T) {
	for _, value := range []sql.NullString{{}, {Valid: true, String: ""}, {Valid: true, String: "auto"}} {
		policy, err := decodeAccelerator(value)
		if err != nil {
			t.Fatal(err)
		}
		if policy != acceleration.Auto {
			t.Fatalf("decoded accelerator = %q, want %q", policy, acceleration.Auto)
		}
	}
}

func TestStoreNormalizesEmptyRuntimeAcceleratorToAuto(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{QMPPath: "/qmp"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Runtime == nil || stored.Runtime.Accelerator != acceleration.Auto {
		t.Fatalf("stored runtime accelerator = %#v, want %q", stored.Runtime, acceleration.Auto)
	}
}

func TestDecodeAcceleratorRejectsInvalidSavedValue(t *testing.T) {
	if _, err := decodeAccelerator(sql.NullString{Valid: true, String: "hvf"}); err == nil {
		t.Fatal("decodeAccelerator accepted an invalid saved value")
	}
}
