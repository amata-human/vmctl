// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/invocation"
)

func TestForceControlCancelsExistingAndNewGracefulWaitsOnlyForItsMachine(t *testing.T) {
	store := MustNew(t.TempDir())
	first, finishFirst, err := store.MachineControlContext(t.Context(), "node", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishFirst()
	second, finishSecond, err := store.MachineControlContext(t.Context(), "node", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishSecond()
	other, finishOther, err := store.MachineControlContext(t.Context(), "other", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishOther()
	force, finishForce, err := store.MachineControlContext(t.Context(), "node", true)
	if err != nil {
		t.Fatal(err)
	}
	defer finishForce()
	late, finishLate, err := store.MachineControlContext(t.Context(), "node", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishLate()
	for _, ctx := range []context.Context{first, second, late} {
		if !errors.Is(context.Cause(ctx), invocation.ErrOperationPreempted) {
			t.Fatalf("graceful cancellation = %v, want force preemption", context.Cause(ctx))
		}
	}
	if force.Err() != nil || other.Err() != nil {
		t.Fatalf("force or unrelated machine was canceled: force=%v other=%v", force.Err(), other.Err())
	}
	finishForce()
	resumed, finishResumed, err := store.MachineControlContext(t.Context(), "node", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishResumed()
	if resumed.Err() != nil {
		t.Fatalf("graceful request after force completion was canceled: %v", resumed.Err())
	}
	finishFirst()
	finishSecond()
	finishOther()
	finishLate()
	finishResumed()
	if len(store.operationCancellations) != 0 {
		t.Fatalf("control registrations leaked: %d", len(store.operationCancellations))
	}
}

func TestForceControlDoesNotBypassPredecessorMachineClaim(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	graceful, finishGraceful, err := store.MachineControlContext(t.Context(), "node", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishGraceful()
	release, err := store.ClaimMachineOperation(graceful, "node")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()
	force, finishForce, err := store.MachineControlContext(t.Context(), "node", true)
	if err != nil {
		t.Fatal(err)
	}
	defer finishForce()
	waitCtx, cancel := context.WithTimeout(force, 25*time.Millisecond)
	defer cancel()
	unwanted, err := store.ClaimMachineOperation(waitCtx, "node")
	if unwanted != nil {
		if releaseErr := unwanted(); releaseErr != nil {
			t.Error(releaseErr)
		}
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("force claim before predecessor released = %v, want deadline", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	releaseForce, err := store.ClaimMachineOperation(force, "node")
	if err != nil {
		t.Fatal(err)
	}
	if err := releaseForce(); err != nil {
		t.Fatal(err)
	}
}

func TestForceCleanupOwnershipPassesToNewestWaiterUntilClaimAccepted(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	_, finishGraceful, err := store.MachineControlContext(t.Context(), "node", false)
	if err != nil {
		t.Fatal(err)
	}
	defer finishGraceful()
	first, finishFirst, err := store.MachineControlContext(t.Context(), "node", true)
	if err != nil {
		t.Fatal(err)
	}
	defer finishFirst()
	if !store.MachineControlNeedsCleanup(first) {
		t.Fatal("force did not own interrupted graceful work")
	}
	finishGraceful()
	second, finishSecond, err := store.MachineControlContext(t.Context(), "node", true)
	if err != nil {
		t.Fatal(err)
	}
	defer finishSecond()
	if store.MachineControlNeedsCleanup(first) || !store.MachineControlNeedsCleanup(second) {
		t.Fatal("newest force did not inherit interrupted work after graceful registration ended")
	}
	store.MachineControlClaimed(second)
	if store.MachineControlNeedsCleanup(first) || store.MachineControlNeedsCleanup(second) {
		t.Fatal("accepted force claim retained abandoned cleanup ownership")
	}
	other, finishOther, err := store.MachineControlContext(t.Context(), "other", true)
	if err != nil {
		t.Fatal(err)
	}
	defer finishOther()
	if store.MachineControlNeedsCleanup(other) {
		t.Fatal("force without preemption requested abandoned cleanup")
	}
}
