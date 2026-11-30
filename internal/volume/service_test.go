// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package volume

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

const testVolumeID = "aa000000-0000-4000-8000-000000000031"

type lostReadyAcknowledgementStore struct {
	*state.Store
	failure error
}

func (s lostReadyAcknowledgementStore) CompareAndSwapVolumePhase(ctx context.Context, id string, expected, desired domain.VolumePhase) (domain.Volume, error) {
	if _, err := s.Store.CompareAndSwapVolumePhase(ctx, id, expected, desired); err != nil {
		return domain.Volume{}, err
	}
	return domain.Volume{}, s.failure
}

func TestImportRetainsCommittedMediaWhenAcknowledgementFails(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	addMediaOwners(t, store)
	payload := []byte("committed image")
	digest := sha256.Sum256(payload)
	lost := errors.New("ready acknowledgement lost")
	service := NewService(lostReadyAcknowledgementStore{Store: store, failure: lost})
	_, err := service.Import(t.Context(), domain.Volume{
		ID: testVolumeID, Name: "committed", Type: domain.VolumeTypeMedia, Phase: domain.VolumeCreating,
		SizeBytes: int64(len(payload)), ContentSHA256: hex.EncodeToString(digest[:]),
		OwnerBMCMachineID: "bmc-id", OwnerTargetID: "target-id", CreatedAt: time.Now(),
	}, bytes.NewReader(payload))
	if !errors.Is(err, lost) {
		t.Fatalf("lost acknowledgement error=%v", err)
	}
	media, err := store.ResolveVolume(t.Context(), testVolumeID)
	if err != nil || media.Phase != domain.VolumeReady {
		t.Fatalf("committed state was removed: %+v %v", media, err)
	}
	if stored, err := os.ReadFile(media.Path); err != nil || !bytes.Equal(stored, payload) {
		t.Fatalf("committed image was removed: %q %v", stored, err)
	}
}

func TestPathRejectsUnsafeVolumeIdentity(t *testing.T) {
	for _, id := range []string{"", ".", "..", "nested/id", "../id"} {
		if path, err := Path(t.TempDir(), id); err == nil {
			t.Errorf("Path(_, %q) = %q, want error", id, path)
		}
	}
}

func TestEnsureCreatesSparseUnformattedBlockFile(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	requested := domain.Volume{
		ID: testVolumeID, Name: "demo/data", SizeBytes: 64 << 20,
		Phase: domain.VolumeCreating, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}
	created, err := NewService(store).Ensure(t.Context(), requested)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(store.Dir(), "volumes", testVolumeID, "disk.raw")
	if created.Phase != domain.VolumeReady || created.Path != wantPath {
		t.Fatalf("created volume = %#v", created)
	}
	info, err := os.Stat(created.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != requested.SizeBytes || info.Mode().Perm() != 0o600 {
		t.Fatalf("block file size/mode = %d/%o", info.Size(), info.Mode().Perm())
	}
	persisted, err := store.ResolveVolume(t.Context(), requested.Name)
	if err != nil || persisted.Path != wantPath || persisted.Phase != domain.VolumeReady {
		t.Fatalf("persisted volume = %#v, %v", persisted, err)
	}
}

func TestEnsureAcceptsReadyVolumeForIntegrityValidation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	service := NewService(store)
	created, err := service.Ensure(t.Context(), domain.Volume{
		ID: testVolumeID, Name: "demo/data", SizeBytes: 1 << 20,
		Phase: domain.VolumeCreating, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	validated, err := service.Ensure(t.Context(), created)
	if err != nil {
		t.Fatal(err)
	}
	if validated != created {
		t.Fatalf("validated volume = %#v, want %#v", validated, created)
	}
}

func TestDestroyRemovesDetachedVolumeAndExactStorage(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	service := NewService(store)
	created, err := service.Ensure(t.Context(), domain.Volume{
		ID: testVolumeID, Name: "demo/data", SizeBytes: 1 << 20,
		Phase: domain.VolumeCreating, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Destroy(t.Context(), created.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveVolume(t.Context(), created.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("ResolveVolume after delete error = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(created.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("volume storage after delete error = %v", err)
	}
}

func TestEnsureRejectsMissingReadyBlockFile(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	requested := domain.Volume{
		ID: testVolumeID, Name: "demo/data", SizeBytes: 1 << 20,
		Phase: domain.VolumeCreating, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	}
	path, err := Path(store.Dir(), requested.ID)
	if err != nil {
		t.Fatal(err)
	}
	requested.Path = path
	saved := requested
	saved.Phase = domain.VolumeReady
	if err := store.AddVolume(t.Context(), saved); err != nil {
		t.Fatal(err)
	}
	_, err = NewService(store).Ensure(t.Context(), requested)
	want := "volume storage operation failed\n" +
		"  volume: demo/data\n" +
		"  stage: inspect block file\n" +
		"  expected path: " + requested.Path + "\n" +
		"  hint: inspect the volume path and retry"
	if err == nil || err.Error() != want {
		t.Fatalf("Ensure error = %q, want %q", err, want)
	}
}

func TestDestroyRefusesAttachedVolume(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	service := NewService(store)
	created, err := service.Ensure(t.Context(), domain.Volume{
		ID: testVolumeID, Name: "demo/data", SizeBytes: 1 << 20,
		Phase: domain.VolumeCreating, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000031", Name: "node", State: domain.MachineStopped,
		Volumes: []domain.VolumeAttachment{{VolumeID: created.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Destroy(t.Context(), created.ID); !errors.Is(err, state.ErrVolumeInUse) {
		t.Fatalf("Destroy error = %v, want ErrVolumeInUse", err)
	} else {
		want := "volume cannot be deleted while attached to a machine\n" +
			"  volume: demo/data\n" +
			"  attached machine: node\n" +
			"  hint: destroy the attached machine before deleting the volume"
		if err.Error() != want {
			t.Fatalf("Destroy error = %q, want %q", err, want)
		}
	}
	if _, err := os.Stat(created.Path); err != nil {
		t.Fatalf("attached volume storage was changed: %v", err)
	}
}

func TestImportStoresOpaqueVerifiedVirtualMedia(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	addMediaOwners(t, store)
	payload := []byte("opaque ext4 image bytes are not interpreted")
	digest := sha256.Sum256(payload)
	request := domain.Volume{
		ID: testVolumeID, Name: "media-aa000000-000", Type: domain.VolumeTypeMedia,
		SizeBytes: int64(len(payload)), Phase: domain.VolumeCreating,
		ContentSHA256: hex.EncodeToString(digest[:]), OwnerBMCMachineID: "bmc-id", OwnerTargetID: "target-id",
		CreatedAt: time.Unix(1, 0).UTC(),
	}
	created, err := NewService(store).Import(t.Context(), request, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(created.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, payload) || created.Type != domain.VolumeTypeMedia || created.Phase != domain.VolumeReady {
		t.Fatalf("created media = %#v, bytes = %q", created, stored)
	}
	info, err := os.Stat(created.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("media mode = %o, want 400", info.Mode().Perm())
	}
	if _, err := NewService(store).DestroyMedia(t.Context(), "bmc-id", "target-id", created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(created.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("media storage after destroy error = %v", err)
	}
}

func TestImportRejectsChecksumAndRemovesCreationIntent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	addMediaOwners(t, store)
	request := domain.Volume{
		ID: testVolumeID, Name: "media-aa000000-000", Type: domain.VolumeTypeMedia,
		SizeBytes: 5, Phase: domain.VolumeCreating, ContentSHA256: strings.Repeat("0", 64),
		OwnerBMCMachineID: "bmc-id", OwnerTargetID: "target-id", CreatedAt: time.Unix(1, 0).UTC(),
	}
	_, err := NewService(store).Import(t.Context(), request, bytes.NewReader([]byte("wrong")))
	if err == nil || !strings.Contains(err.Error(), "virtual media checksum does not match the upload") {
		t.Fatalf("Import error = %v", err)
	}
	if _, err := store.ResolveVolume(t.Context(), request.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("ResolveVolume after rejected upload error = %v", err)
	}
	path, err := Path(store.Dir(), request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected media storage error = %v", err)
	}
}

func addMediaOwners(t *testing.T, store *state.Store) {
	t.Helper()
	for _, machine := range []domain.Machine{
		{ID: "bmc-id", Name: "bmc", State: domain.MachineStopped},
		{ID: "target-id", Name: "target", State: domain.MachineStopped},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), "bmc-id", "target-id", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
}
