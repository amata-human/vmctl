// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package media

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

func TestConfigurePowerBindingDestroysOldPairMedia(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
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
	payload := []byte("complete opaque filesystem image")
	digest := sha256.Sum256(payload)
	service := NewService(store)
	service.NewID = func() (string, error) { return "media-id", nil }
	service.Now = func() time.Time { return time.Unix(2, 0) }
	binding := domain.PowerBinding{BMCMachineID: "bmc-id", TargetMachineID: "target-id"}
	created, err := service.Create(t.Context(), binding, int64(len(payload)), hex.EncodeToString(digest[:]), bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Insert(t.Context(), binding, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigurePowerBinding(t.Context(), binding.BMCMachineID, "", time.Unix(3, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveVolume(t.Context(), created.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("ResolveVolume after relationship removal error = %v", err)
	}
	if _, err := store.PowerBindingForCID(t.Context(), 0); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("PowerBindingForCID after relationship removal error = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(created.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("media storage after relationship removal error = %v", err)
	}
}

func TestReconcilePreservesActiveUploadAndRemovesInterruptedUpload(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, id := range []string{"bmc", "target"} {
		if err := store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), "bmc", "target", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	upload := domain.Volume{ID: "upload", Name: "upload", Type: domain.VolumeTypeMedia,
		Path: filepath.Join(store.Dir(), "volumes", "upload", "disk.raw"), SizeBytes: 4096,
		Phase: domain.VolumeCreating, OwnerBMCMachineID: "bmc", OwnerTargetID: "target",
		ContentSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", CreatedAt: time.Unix(1, 0)}
	if err := store.AddVolume(t.Context(), upload); err != nil {
		t.Fatal(err)
	}
	// The vsock broker holds this claim throughout an upload. Reconciliation
	// must leave its creating record alone until that operation has finished.
	release, err := store.ClaimMachineOperation(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(store)
	reconcileErr := service.Reconcile(t.Context())
	saved, resolveErr := store.ResolveVolume(t.Context(), upload.ID)
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if reconcileErr != nil || resolveErr != nil || saved.Phase != domain.VolumeCreating {
		t.Fatalf("active upload after reconciliation = %#v, %v, %v", saved, reconcileErr, resolveErr)
	}
	// Once no operation owns the unfinished upload, startup recovery removes it.
	if err := service.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveVolume(t.Context(), upload.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("interrupted upload after reconciliation = %v", err)
	}
}

type quotaReadTrap struct{ reads int }

func (r *quotaReadTrap) Read([]byte) (int, error) {
	r.reads++
	return 0, errors.New("upload body must not be read")
}

func TestMediaQuotaRejectsBeforeReadingUpload(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, id := range []string{"bmc", "target"} {
		if err := store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), "bmc", "target", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	existing := domain.Volume{ID: "existing", Name: "existing", Type: domain.VolumeTypeMedia, SizeBytes: 8 << 30, Phase: domain.VolumeReady, ContentSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", OwnerBMCMachineID: "bmc", OwnerTargetID: "target", CreatedAt: time.Unix(1, 0)}
	if err := store.AddVolume(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	service := NewService(store)
	service.NewID = func() (string, error) { return "rejected", nil }
	body := &quotaReadTrap{}
	_, err := service.Create(t.Context(), domain.PowerBinding{BMCMachineID: "bmc", TargetMachineID: "target"}, 1, existing.ContentSHA256, body)
	if err == nil || !strings.Contains(err.Error(), "virtual media quota would be exceeded") {
		t.Fatalf("upload error = %v", err)
	}
	if body.reads != 0 {
		t.Fatalf("read upload body %d times before rejecting quota", body.reads)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "volumes", "rejected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected upload created storage: %v", err)
	}
}

type failingMediaClaims struct {
	Store
	calls []string
}

func (*failingMediaClaims) ListVolumes(context.Context) ([]domain.Volume, error) {
	return []domain.Volume{
		{ID: "first", Type: domain.VolumeTypeMedia, Phase: domain.VolumeCreating, OwnerTargetID: "first"},
		{ID: "second", Type: domain.VolumeTypeMedia, Phase: domain.VolumeCreating, OwnerTargetID: "second"},
	}, nil
}

func (s *failingMediaClaims) TryClaimMachineOperation(_ context.Context, target string) (func() error, bool, error) {
	s.calls = append(s.calls, target)
	return nil, false, errors.New("claim unavailable for " + target)
}

func TestReconcileAttemptsEveryMediaVolume(t *testing.T) {
	store := &failingMediaClaims{}
	service := NewService(store)
	err := service.Reconcile(t.Context())
	if len(store.calls) != 2 || err == nil || !strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "second") {
		t.Fatalf("media attempts = %v, failures = %v", store.calls, err)
	}
}
