// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package tpmclear

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func pendingFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tpm")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state"), []byte("owner data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := StageClear(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStateSyncPrecedesRequestRemoval(t *testing.T) {
	dir := pendingFixture(t)
	var events []string
	ops := defaultOperations()
	ops.clear = func(context.Context, string) error { events = append(events, "clear"); return nil }
	ops.syncState = func(path string) error {
		events = append(events, "state sync")
		if _, err := os.Stat(PendingPath(dir)); err != nil {
			return err
		}
		return syncTPMState(path)
	}
	ops.remove = func(path string) error { events = append(events, "remove"); return os.Remove(path) }
	ops.syncParent = func(path string) error { events = append(events, "parent sync"); return syncParent(path) }
	if err := applyPendingClear(t.Context(), dir, ops); err != nil {
		t.Fatal(err)
	}
	if want := []string{"clear", "state sync", "remove", "parent sync"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("commit order = %v, want %v", events, want)
	}
}

func TestStateSyncFailureRetainsRequest(t *testing.T) {
	dir := pendingFixture(t)
	cause := errors.New("state fsync failed")
	ops := defaultOperations()
	ops.clear = func(context.Context, string) error { return nil }
	ops.syncState = func(string) error { return cause }
	err := applyPendingClear(t.Context(), dir, ops)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "retained for retry") {
		t.Fatalf("state sync failure lost: %v", err)
	}
	if _, err := os.Stat(PendingPath(dir)); err != nil {
		t.Fatalf("uncommitted clear request was lost: %v", err)
	}
}

func TestRetryConfirmsRequestRemovalDurability(t *testing.T) {
	dir := pendingFixture(t)
	cause := errors.New("directory fsync failed")
	clears, syncs := 0, 0
	ops := defaultOperations()
	ops.clear = func(context.Context, string) error { clears++; return nil }
	ops.syncParent = func(path string) error {
		syncs++
		if syncs < 3 {
			return cause
		}
		return syncParent(path)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := applyPendingClear(t.Context(), dir, ops)
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "persistence unconfirmed") {
			t.Fatalf("attempt %d allowed an unconfirmed unlink: %v", attempt, err)
		}
		if _, err := os.Stat(PendingPath(dir)); !os.IsNotExist(err) {
			t.Fatalf("unlink did not occur: %v", err)
		}
	}
	if err := applyPendingClear(t.Context(), dir, ops); err != nil {
		t.Fatal(err)
	}
	if clears != 1 || syncs != 3 {
		t.Fatalf("retry replayed clear or skipped synchronization: clears=%d syncs=%d", clears, syncs)
	}
}

func TestRemovalFailureRetainsDurableRequest(t *testing.T) {
	dir := pendingFixture(t)
	cause := errors.New("unlink failed")
	ops := defaultOperations()
	ops.clear = func(context.Context, string) error { return nil }
	ops.remove = func(string) error { return cause }
	err := applyPendingClear(t.Context(), dir, ops)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "retained for retry") {
		t.Fatalf("unlink failure lost: %v", err)
	}
	if _, err := os.Stat(PendingPath(dir)); err != nil {
		t.Fatal(err)
	}
}

func TestStateSyncRejectsSymlinks(t *testing.T) {
	dir := pendingFixture(t)
	if err := os.Symlink("state", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syncTPMState(dir); err == nil {
		t.Fatal("accepted non-regular TPM state")
	}
}
