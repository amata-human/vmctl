// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestFrozenGroupClaimsEveryMachineUntilCaptureFinishes(t *testing.T) {
	store := state.MustNew(t.TempDir())
	for _, id := range []string{"one", "two"} {
		if err := store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineFrozen, Runtime: &domain.Runtime{Generation: id}}); err != nil {
			t.Fatal(err)
		}
	}
	service := NewMachineService(store, nil, &fakeBackend{}, nil)
	expected := errors.New("capture interrupted")
	err := service.WithFrozenMachines(t.Context(), []string{"two", "one", "two"}, func(machines []domain.Machine) error {
		if len(machines) != 2 {
			return errors.New("duplicate machine captured")
		}
		for _, m := range machines {
			release, acquired, err := store.TryClaimMachineOperation(t.Context(), m.ID)
			if err != nil {
				return err
			}
			if acquired {
				return errors.Join(errors.New("missing claim"), release())
			}
		}
		return expected
	})
	if !errors.Is(err, expected) {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two"} {
		release, acquired, err := store.TryClaimMachineOperation(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !acquired {
			t.Fatal("leaked claim")
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInterruptedCheckpointRestoreNeverColdBoots(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	m := domain.Machine{ID: "one", Name: "one", State: domain.MachineStopped, BootIntent: &domain.BootIntent{ID: "restore", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, RestoreExecution: "/saved/execution.bin", LeavePaused: true}}
	if err := store.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	service := NewMachineService(store, nil, nil, nil)
	_, err := service.resumeRestart(t.Context(), m.ID)
	var diagnosticError *diagnostic.Error
	if !errors.As(err, &diagnosticError) || diagnosticError.Code != diagnostic.CodeConflict || diagnosticError.Summary != "checkpoint restore was interrupted" {
		t.Fatalf("unexpected recovery: %v", err)
	}
}

func TestCheckpointBootCoreCommitsFrozen(t *testing.T) {
	m := domain.Machine{ID: "one", Name: "one", State: domain.MachineStopped, BootSetting: &domain.BootSetting{ID: "next-boot", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}}
	accepted, err := stepBoot(m, bootEvent{Kind: bootAcceptStart, IntentID: "checkpoint", RestoreExecution: "/execution.bin", LeavePaused: true})
	if err != nil {
		t.Fatal(err)
	}
	if accepted.Machine.BootIntent.RestoreExecution != "/execution.bin" || !accepted.Machine.BootIntent.LeavePaused {
		t.Fatal("lost checkpoint boot intent")
	}
	completed, err := stepBoot(accepted.Machine, bootEvent{Kind: bootExecutionCommitted, IntentID: "checkpoint", ExpectedState: domain.MachineStopped, Runtime: &domain.Runtime{Generation: "loaded"}})
	if err != nil {
		t.Fatal(err)
	}
	if completed.Machine.BootSetting == nil || completed.Machine.BootSetting.ID != "next-boot" {
		t.Fatal("restore consumed next boot selection")
	}
	if completed.Machine.State != domain.MachineFrozen || completed.Machine.BootIntent != nil {
		t.Fatal("checkpoint did not commit paused")
	}
}
