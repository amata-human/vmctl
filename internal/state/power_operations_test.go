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

func TestPowerOperationLifecyclePersistsHistoryAndSupersession(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, machine := range []domain.Machine{
		{ID: "bmc-id", Name: "bmc", State: domain.MachineRunning},
		{ID: "target-id", Name: "target", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	first := domain.PowerOperation{
		ID: "graceful-id", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id",
		Action: domain.PowerActionGracefulRestart, Status: domain.PowerOperationAccepted,
		Phase: "accepted", CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0),
	}
	if err := store.AddPowerOperation(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if started, err := store.StartPowerOperation(t.Context(), first.ID, "waiting_poweroff", formatTime(time.Unix(2, 0))); err != nil || !started {
		t.Fatal(err)
	}
	active, err := store.ActivePowerOperation(t.Context(), first.TargetMachineID)
	if err != nil || active.ID != first.ID || active.Status != domain.PowerOperationRunning || active.Phase != "waiting_poweroff" {
		t.Fatalf("active operation = %#v, %v", active, err)
	}
	second := domain.PowerOperation{
		ID: "force-id", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id",
		Action: domain.PowerActionForceRestart, Status: domain.PowerOperationAccepted,
		Phase: "accepted", CreatedAt: time.Unix(3, 0), UpdatedAt: time.Unix(3, 0),
	}
	if err := store.ReplacePowerOperation(t.Context(), first.ID, second); err != nil {
		t.Fatal(err)
	}
	superseded, err := store.PowerOperation(t.Context(), first.ID)
	if err != nil || superseded.Status != domain.PowerOperationSuperseded || superseded.SupersededByOperationID != second.ID {
		t.Fatalf("superseded operation = %#v, %v", superseded, err)
	}
	if err := store.CompletePowerOperation(t.Context(), second.ID, formatTime(time.Unix(4, 0))); err != nil {
		t.Fatal(err)
	}
	latest, err := store.LatestPowerOperation(t.Context(), second.TargetMachineID)
	if err != nil || latest.ID != second.ID || latest.Status != domain.PowerOperationSucceeded {
		t.Fatalf("latest operation = %#v, %v", latest, err)
	}
	if _, err := store.ActivePowerOperation(t.Context(), second.TargetMachineID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("active terminal operation error = %v, want not found", err)
	}
}

func TestFailedGracefulPowerOperationRetainsRecommendation(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, machine := range []domain.Machine{
		{ID: "bmc-id", Name: "bmc", State: domain.MachineRunning},
		{ID: "target-id", Name: "target", State: domain.MachineRunning},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	operation := domain.PowerOperation{
		ID: "operation-id", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id",
		Action: domain.PowerActionGracefulRestart, Status: domain.PowerOperationAccepted,
		CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0),
	}
	if err := store.AddPowerOperation(t.Context(), operation); err != nil {
		t.Fatal(err)
	}
	if err := store.FailPowerOperation(t.Context(), operation.ID, "graceful_shutdown_timeout",
		"target did not complete graceful shutdown before the deadline",
		domain.PowerActionForceRestart, formatTime(time.Unix(2, 0))); err != nil {
		t.Fatal(err)
	}
	failed, err := store.LatestFailedGracefulRestart(t.Context(), operation.TargetMachineID)
	if err != nil || failed.Failure == nil || failed.Failure.Code != "graceful_shutdown_timeout" ||
		failed.RecommendedAction != domain.PowerActionForceRestart {
		t.Fatalf("failed operation = %#v, %v", failed, err)
	}
}
