// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMachineOperationClaimsSerializeSeparateStores(t *testing.T) {
	directory := t.TempDir()
	first := MustNew(directory)
	second := MustNew(directory)
	t.Cleanup(func() {
		if err := errors.Join(second.Close(), first.Close()); err != nil {
			t.Error(err)
		}
	})

	releaseFirst, err := first.ClaimMachineOperation(t.Context(), "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
	defer cancel()
	if release, claimErr := second.ClaimMachineOperation(waitCtx, "machine-id"); !errors.Is(claimErr, context.DeadlineExceeded) {
		if release != nil {
			if releaseErr := release(); releaseErr != nil {
				t.Errorf("release unexpected competing claim: %v", releaseErr)
			}
		}
		t.Fatalf("competing claim error = %v, want context deadline exceeded", claimErr)
	}
	if err := releaseFirst(); err != nil {
		t.Fatal(err)
	}

	releaseSecond, err := second.ClaimMachineOperation(t.Context(), "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	if err := releaseSecond(); err != nil {
		t.Fatal(err)
	}
	lockName, err := machineOperationLockName("machine-id")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(directory, lockName))
	if err != nil {
		t.Fatal(err)
	}
	if permissions := info.Mode().Perm(); permissions != 0o600 {
		t.Fatalf("operation lock permissions = %o, want 600", permissions)
	}
}

func TestMachineOperationClaimsSerializeGoroutinesInMemory(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	releaseFirst, err := store.ClaimMachineOperation(t.Context(), "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if release, claimErr := store.ClaimMachineOperation(waitCtx, "machine-id"); !errors.Is(claimErr, context.DeadlineExceeded) {
		if release != nil {
			if releaseErr := release(); releaseErr != nil {
				t.Errorf("release unexpected competing claim: %v", releaseErr)
			}
		}
		t.Fatalf("competing claim error = %v, want context deadline exceeded", claimErr)
	}
	if err := releaseFirst(); err != nil {
		t.Fatal(err)
	}
	store.operationMu.Lock()
	remaining := len(store.operationClaims)
	store.operationMu.Unlock()
	if remaining != 0 {
		t.Fatalf("in-memory operation claims after release = %d, want 0", remaining)
	}
}

func TestMachineOperationClaimsDoNotSerializeDifferentMachines(t *testing.T) {
	directory := t.TempDir()
	first := MustNew(directory)
	second := MustNew(directory)
	t.Cleanup(func() {
		if err := errors.Join(second.Close(), first.Close()); err != nil {
			t.Error(err)
		}
	})

	releaseFirst, err := first.ClaimMachineOperation(t.Context(), "first-machine")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := releaseFirst(); err != nil {
			t.Error(err)
		}
	}()
	releaseSecond, err := second.ClaimMachineOperation(t.Context(), "second-machine")
	if err != nil {
		t.Fatal(err)
	}
	if err := releaseSecond(); err != nil {
		t.Fatal(err)
	}
}

func TestTryMachineOperationClaimSkipsBusyMachineAcrossStores(t *testing.T) {
	directory := t.TempDir()
	first := MustNew(directory)
	second := MustNew(directory)
	t.Cleanup(func() {
		if err := errors.Join(second.Close(), first.Close()); err != nil {
			t.Error(err)
		}
	})

	releaseFirst, err := first.ClaimMachineOperation(t.Context(), "busy-machine")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		store *Store
	}{
		{name: "shared store", store: first},
		{name: "separate store", store: second},
	} {
		release, acquired, claimErr := test.store.TryClaimMachineOperation(t.Context(), "busy-machine")
		if claimErr != nil {
			t.Fatalf("%s try claim error = %v", test.name, claimErr)
		}
		if acquired || release != nil {
			t.Fatalf("%s try claim = acquired %t, release present %t; want busy", test.name, acquired, release != nil)
		}
	}

	releaseOther, acquired, err := second.TryClaimMachineOperation(t.Context(), "other-machine")
	if err != nil || !acquired || releaseOther == nil {
		t.Fatalf("other machine try claim = acquired %t, release present %t, error %v", acquired, releaseOther != nil, err)
	}
	if err := releaseOther(); err != nil {
		t.Fatal(err)
	}
	if err := releaseFirst(); err != nil {
		t.Fatal(err)
	}

	releaseRecovered, acquired, err := second.TryClaimMachineOperation(t.Context(), "busy-machine")
	if err != nil || !acquired || releaseRecovered == nil {
		t.Fatalf("released machine try claim = acquired %t, release present %t, error %v", acquired, releaseRecovered != nil, err)
	}
	if err := releaseRecovered(); err != nil {
		t.Fatal(err)
	}
}
