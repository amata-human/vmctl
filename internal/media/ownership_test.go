// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package media_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	vmmedia "github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestDeviceMediaOwnershipLivesInDatabase(t *testing.T) {
	store, owner := fixture(t)
	payload := []byte("database-owned image")
	v, err := vmmedia.NewService(store).Import(t.Context(), content(owner, payload), bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// A database-only copy must retain ownership even when all volume files
	// are unavailable. Boot content validation remains a separate operation.
	database, err := os.ReadFile(filepath.Join(store.Dir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.db"), database, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(store.Dir(), "volumes")); err != nil {
		t.Fatal(err)
	}
	reopened := state.MustNew(dir)
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	got, err := reopened.ResolveVolume(t.Context(), v.ID)
	if err != nil {
		t.Fatalf("database does not contain media ownership: %v", err)
	}
	if got.OwnerTargetID != v.OwnerTargetID || !reflect.DeepEqual(got.BootSelection(), v.BootSelection()) {
		t.Fatalf("database lost media identity: got %+v, want %+v", got, v)
	}
}
