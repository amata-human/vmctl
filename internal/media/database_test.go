// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package media_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmmedia "github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestDeviceMediaReopensWithDatabaseOwnership(t *testing.T) {
	store, owner := fixture(t)
	payload := []byte("durable image")
	v, err := vmmedia.NewService(store).Import(t.Context(), content(owner, payload), bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := state.MustNew(store.Dir())
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	got, err := reopened.ResolveVolume(t.Context(), v.ID)
	if err != nil || !reflect.DeepEqual(got.BootSelection(), v.BootSelection()) || got.OwnerTargetID != v.OwnerTargetID {
		t.Fatalf("reopened volume=%+v error=%v", got, err)
	}
	if _, err := vmmedia.NewService(reopened).ResolveBoot(t.Context(), v.OwnerTargetID, v.BootSelection()); err != nil {
		t.Fatal(err)
	}
	if err := vmmedia.NewService(reopened).DestroyOwnedByMachine(t.Context(), v.OwnerTargetID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "volumes", v.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("media directory after deletion: %v", err)
	}
}

func TestDeviceMediaDeletionRetainsOwnershipUntilCatalogRemoval(t *testing.T) {
	store, owner := fixture(t)
	payload := []byte("interrupted deletion")
	v, err := vmmedia.NewService(store).Import(t.Context(), content(owner, payload), bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginDeviceMediaVolumeRemoval(t.Context(), owner.OwnerTargetID, v.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate a process stopping after payload deletion but before SQL DELETE.
	if err := os.RemoveAll(filepath.Dir(v.Path)); err != nil {
		t.Fatal(err)
	}
	got, err := store.ResolveVolume(t.Context(), v.ID)
	if err != nil || got.Phase != domain.VolumeDeleting || !reflect.DeepEqual(got.OwnerDevice, v.OwnerDevice) {
		t.Fatalf("lost cleanup owner: %+v %v", got, err)
	}
	if err := vmmedia.NewService(store).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveVolume(t.Context(), v.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("volume remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "volumes", v.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("media storage remains: %v", err)
	}
}

func TestDeviceMediaCannotBecomeDataOrLoseItsOwner(t *testing.T) {
	store, owner := fixture(t)
	payload := []byte("owned image")
	v, err := vmmedia.NewService(store).Import(t.Context(), content(owner, payload), bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Remove(t.Context(), owner.OwnerTargetID); !diagnostic.IsCode(err, diagnostic.CodeConflict) {
		t.Fatalf("removed media owner: %v", err)
	}
	if _, err := store.Update(t.Context(), owner.OwnerTargetID, func(m *domain.Machine) error {
		m.Volumes = []domain.VolumeAttachment{{VolumeID: v.ID, Type: domain.VolumeTypeData}}
		return nil
	}); err == nil {
		t.Fatal("managed boot image attached as writable data")
	}
	if _, err := store.BeginVolumeRemoval(t.Context(), v.ID); !errors.Is(err, state.ErrManagedMediaVolume) {
		t.Fatalf("managed media allowed ordinary data deletion: %v", err)
	}
}
