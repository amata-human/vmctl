// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
	vmvolume "github.com/NVIDIA/vmctl/internal/volume"
)

const mediaRecoveryID = "aa000000-0000-4000-8000-000000000032"

type mediaRecoveryFixture struct {
	store    *state.Store
	stateDir string
	service  Service
	binding  domain.PowerBinding
	payload  []byte
	digest   string
	path     string

	expectedReady    bool
	expectedInserted bool
	expectedAbsent   bool
}

func newMediaRecoveryFixture(t *testing.T) *mediaRecoveryFixture {
	t.Helper()
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	fixture := &mediaRecoveryFixture{
		store: store, stateDir: stateDir,
		binding: domain.PowerBinding{BMCMachineID: "bmc-id", TargetMachineID: "target-id"},
		payload: []byte("complete opaque virtual media block image"),
	}
	digest := sha256.Sum256(fixture.payload)
	fixture.digest = hex.EncodeToString(digest[:])
	var err error
	fixture.path, err = vmvolume.Path(stateDir, mediaRecoveryID)
	if err != nil {
		t.Fatal(err)
	}
	for _, machine := range []domain.Machine{
		{ID: fixture.binding.BMCMachineID, Name: "bmc", State: domain.MachineStopped},
		{ID: fixture.binding.TargetMachineID, Name: "target", State: domain.MachineStopped},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), fixture.binding.BMCMachineID, fixture.binding.TargetMachineID, time.Unix(1, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	fixture.resetService()
	t.Cleanup(func() {
		if fixture.store != nil {
			if err := fixture.store.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	return fixture
}

func (f *mediaRecoveryFixture) resetService() {
	f.service = NewService(f.store)
	f.service.NewID = func() (string, error) { return mediaRecoveryID, nil }
	f.service.Now = func() time.Time { return time.Unix(2, 0).UTC() }
}

func (f *mediaRecoveryFixture) create(ctx context.Context) (domain.Volume, error) {
	return f.service.Create(ctx, f.binding, int64(len(f.payload)), f.digest, bytes.NewReader(f.payload))
}

func (f *mediaRecoveryFixture) createReady(t *testing.T) domain.Volume {
	t.Helper()
	created, err := f.create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func (f *mediaRecoveryFixture) creatingVolume() domain.Volume {
	return domain.Volume{
		ID: mediaRecoveryID, Name: "media-" + mediaRecoveryID[:12], Type: domain.VolumeTypeMedia,
		Path: f.path, SizeBytes: int64(len(f.payload)), Phase: domain.VolumeCreating,
		ContentSHA256: f.digest, OwnerBMCMachineID: f.binding.BMCMachineID,
		OwnerTargetID: f.binding.TargetMachineID, CreatedAt: time.Unix(2, 0).UTC(),
	}
}

func (f *mediaRecoveryFixture) reopen(t *testing.T) {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := state.New(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	f.resetService()
}

func (f *mediaRecoveryFixture) reconcile(ctx context.Context) error {
	if err := f.service.Reconcile(ctx); err != nil {
		return err
	}
	// Recovery is itself idempotent, including when vmd restarts again before
	// accepting a new client request.
	return f.service.Reconcile(ctx)
}

func (f *mediaRecoveryFixture) inspectCreateStateAtBoot(t *testing.T) {
	t.Helper()
	f.reopen(t)
	volume, err := f.store.ResolveVolume(t.Context(), mediaRecoveryID)
	switch {
	case errors.Is(err, identifier.ErrNotFound):
		f.expectedReady = false
	case err != nil:
		t.Fatal(err)
	case volume.Phase == domain.VolumeReady:
		f.expectedReady = true
	case volume.Phase == domain.VolumeCreating:
		f.expectedReady = false
	default:
		t.Fatalf("virtual media state at boot = %q, want creating, ready, or absent", volume.Phase)
	}
}

func (f *mediaRecoveryFixture) inspectAttachmentAtBoot(t *testing.T) {
	t.Helper()
	f.reopen(t)
	volume, err := f.store.ResolveVolume(t.Context(), mediaRecoveryID)
	if err != nil {
		t.Fatal(err)
	}
	if volume.Phase != domain.VolumeReady {
		t.Fatalf("virtual media state at boot = %q, want ready", volume.Phase)
	}
	switch volume.AttachedMachineID {
	case "":
		f.expectedInserted = false
	case f.binding.TargetMachineID:
		f.expectedInserted = true
	default:
		t.Fatalf("virtual media attachment at boot = %q", volume.AttachedMachineID)
	}
}

func (f *mediaRecoveryFixture) inspectDestroyStateAtBoot(t *testing.T) {
	t.Helper()
	f.reopen(t)
	volume, err := f.store.ResolveVolume(t.Context(), mediaRecoveryID)
	switch {
	case errors.Is(err, identifier.ErrNotFound):
		f.expectedAbsent = true
	case err != nil:
		t.Fatal(err)
	case volume.Phase == domain.VolumeReady:
		f.expectedAbsent = false
	case volume.Phase == domain.VolumeDeleting:
		f.expectedAbsent = true
	default:
		t.Fatalf("virtual media state at boot = %q, want ready, deleting, or absent", volume.Phase)
	}
}

func (f *mediaRecoveryFixture) assertReady(t *testing.T, inserted bool) {
	t.Helper()
	listed, err := f.service.List(t.Context(), f.binding)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("List() after recovery = %#v, want one virtual media device", listed)
	}
	volume := listed[0]
	if volume.ID != mediaRecoveryID || volume.Type != domain.VolumeTypeMedia || volume.Phase != domain.VolumeReady ||
		volume.ContentSHA256 != f.digest || volume.OwnerBMCMachineID != f.binding.BMCMachineID ||
		volume.OwnerTargetID != f.binding.TargetMachineID || (volume.AttachedMachineID != "") != inserted {
		t.Fatalf("recovered virtual media = %#v", volume)
	}
	contents, err := os.ReadFile(f.path) // #nosec G304 -- the path is derived from the test state directory and fixed test UUID
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(contents, f.payload) {
		t.Fatalf("recovered virtual media contents = %q", contents)
	}
	info, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("recovered virtual media permissions = %o, want 400", info.Mode().Perm())
	}
	target, err := f.store.Resolve(t.Context(), f.binding.TargetMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if !inserted {
		if len(target.Volumes) != 0 {
			t.Fatalf("target attachments after recovery = %#v, want none", target.Volumes)
		}
		return
	}
	if len(target.Volumes) != 1 || target.Volumes[0].VolumeID != mediaRecoveryID ||
		target.Volumes[0].Type != domain.VolumeTypeMedia || !target.Volumes[0].ReadOnly ||
		target.Volumes[0].OwnerBMCID != f.binding.BMCMachineID || target.Volumes[0].OwnerTargetID != f.binding.TargetMachineID {
		t.Fatalf("target attachments after recovery = %#v", target.Volumes)
	}
}

func (f *mediaRecoveryFixture) assertAbsent(t *testing.T) {
	t.Helper()
	listed, err := f.service.List(t.Context(), f.binding)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 0 {
		t.Fatalf("List() after recovery = %#v, want no virtual media devices", listed)
	}
	if _, err := f.store.ResolveVolume(t.Context(), mediaRecoveryID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("ResolveVolume() after recovery error = %v, want not found", err)
	}
	if _, err := os.Stat(filepath.Dir(f.path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("virtual media storage after recovery error = %v, want not found", err)
	}
}

func TestMediaCreateBootRecoveryAfterEveryMutableAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*mediaRecoveryFixture]{
		New: newMediaRecoveryFixture,
		Run: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			_, err := fixture.create(ctx)
			if err == nil {
				fixture.expectedReady = true
			}
			return err
		},
		Recover: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			return fixture.reconcile(ctx)
		},
		BeforeRecover: func(t *testing.T, fixture *mediaRecoveryFixture) {
			fixture.inspectCreateStateAtBoot(t)
		},
		Verify: func(t *testing.T, fixture *mediaRecoveryFixture) {
			if fixture.expectedReady {
				fixture.assertReady(t, false)
				return
			}
			fixture.assertAbsent(t)
		},
		CancelAtActions: true,
		WantPlan: []string{
			"register volume creation intent",
			"create virtual media storage directory",
			"store uploaded virtual media block image",
			"update volume state",
		},
	})
}

func TestMediaCreateBootRecoveryRemovesEveryInterruptedUploadShape(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*testing.T, *mediaRecoveryFixture)
	}{
		{name: "creation intent only", prepare: func(*testing.T, *mediaRecoveryFixture) {}},
		{name: "storage directory created", prepare: func(t *testing.T, fixture *mediaRecoveryFixture) {
			if err := os.MkdirAll(filepath.Dir(fixture.path), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "partial temporary upload", prepare: func(t *testing.T, fixture *mediaRecoveryFixture) {
			if err := os.MkdirAll(filepath.Dir(fixture.path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fixture.path+".upload", fixture.payload[:len(fixture.payload)/2], 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "complete temporary upload", prepare: func(t *testing.T, fixture *mediaRecoveryFixture) {
			if err := os.MkdirAll(filepath.Dir(fixture.path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fixture.path+".upload", fixture.payload, 0o400); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "renamed image before ready commit", prepare: func(t *testing.T, fixture *mediaRecoveryFixture) {
			if err := os.MkdirAll(filepath.Dir(fixture.path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fixture.path, fixture.payload, 0o400); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newMediaRecoveryFixture(t)
			if err := fixture.store.AddVolume(t.Context(), fixture.creatingVolume()); err != nil {
				t.Fatal(err)
			}
			test.prepare(t, fixture)
			fixture.reopen(t)
			if err := fixture.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			fixture.assertAbsent(t)
		})
	}
}

func TestMediaInsertBootRecoveryAfterEveryMutableAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*mediaRecoveryFixture]{
		New: func(t *testing.T) *mediaRecoveryFixture {
			fixture := newMediaRecoveryFixture(t)
			fixture.createReady(t)
			return fixture
		},
		Run: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			_, err := fixture.service.Insert(ctx, fixture.binding, mediaRecoveryID)
			if err == nil {
				fixture.expectedInserted = true
			}
			return err
		},
		Recover: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			return fixture.reconcile(ctx)
		},
		BeforeRecover: func(t *testing.T, fixture *mediaRecoveryFixture) {
			fixture.inspectAttachmentAtBoot(t)
		},
		Verify: func(t *testing.T, fixture *mediaRecoveryFixture) {
			fixture.assertReady(t, fixture.expectedInserted)
		},
		CancelAtActions: true,
		WantPlan:        []string{"insert BMC virtual media"},
	})
}

func TestMediaEjectBootRecoveryAfterEveryMutableAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*mediaRecoveryFixture]{
		New: func(t *testing.T) *mediaRecoveryFixture {
			fixture := newMediaRecoveryFixture(t)
			fixture.createReady(t)
			if _, err := fixture.service.Insert(t.Context(), fixture.binding, mediaRecoveryID); err != nil {
				t.Fatal(err)
			}
			fixture.expectedInserted = true
			return fixture
		},
		Run: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			_, err := fixture.service.Eject(ctx, fixture.binding, mediaRecoveryID)
			if err == nil {
				fixture.expectedInserted = false
			}
			return err
		},
		Recover: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			return fixture.reconcile(ctx)
		},
		BeforeRecover: func(t *testing.T, fixture *mediaRecoveryFixture) {
			fixture.inspectAttachmentAtBoot(t)
		},
		Verify: func(t *testing.T, fixture *mediaRecoveryFixture) {
			fixture.assertReady(t, fixture.expectedInserted)
		},
		CancelAtActions: true,
		WantPlan:        []string{"eject BMC virtual media"},
	})
}

func TestMediaDestroyBootRecoveryAfterEveryMutableAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*mediaRecoveryFixture]{
		New: func(t *testing.T) *mediaRecoveryFixture {
			fixture := newMediaRecoveryFixture(t)
			fixture.createReady(t)
			return fixture
		},
		Run: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			_, err := fixture.service.Destroy(ctx, fixture.binding, mediaRecoveryID)
			if err == nil {
				fixture.expectedAbsent = true
			}
			return err
		},
		Recover: func(ctx context.Context, fixture *mediaRecoveryFixture) error {
			return fixture.reconcile(ctx)
		},
		BeforeRecover: func(t *testing.T, fixture *mediaRecoveryFixture) {
			fixture.inspectDestroyStateAtBoot(t)
		},
		Verify: func(t *testing.T, fixture *mediaRecoveryFixture) {
			if fixture.expectedAbsent {
				fixture.assertAbsent(t)
				return
			}
			fixture.assertReady(t, false)
		},
		CancelAtActions: true,
		WantPlan: []string{
			"register virtual media deletion intent",
			"remove volume block storage",
			"remove volume state",
		},
	})
}

func TestMediaListReportsCommittedStateAfterBootRecovery(t *testing.T) {
	fixture := newMediaRecoveryFixture(t)
	fixture.createReady(t)
	if _, err := fixture.service.Insert(t.Context(), fixture.binding, mediaRecoveryID); err != nil {
		t.Fatal(err)
	}
	fixture.reopen(t)
	if err := fixture.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixture.assertReady(t, true)
}
