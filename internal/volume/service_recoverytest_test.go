// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package volume

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

type volumeRecoveryFixture struct {
	store    *state.Store
	stateDir string
	request  domain.Volume
}

func newVolumeRecoveryFixture(t *testing.T) *volumeRecoveryFixture {
	stateDir := t.TempDir()
	fixture := &volumeRecoveryFixture{
		store: state.MustNew(stateDir), stateDir: stateDir,
		request: domain.Volume{
			ID: testVolumeID, Name: "demo/data", SizeBytes: 1 << 20,
			Phase: domain.VolumeCreating, Stack: "demo", CreatedAt: time.Unix(1, 0).UTC(),
		},
	}
	// Initialize the schema before the action attempt's deliberately short
	// timeout so the recovery matrix measures volume actions, not database
	// startup under host load.
	if _, err := fixture.store.ListVolumes(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if fixture.store != nil {
			if err := fixture.store.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	return fixture
}

func (f *volumeRecoveryFixture) reopen(t *testing.T) {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := state.New(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
}

func TestVolumeCreationRecoversAfterEveryAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*volumeRecoveryFixture]{
		New:            newVolumeRecoveryFixture,
		AttemptTimeout: 5 * time.Second,
		Run: func(ctx context.Context, fixture *volumeRecoveryFixture) error {
			_, err := NewService(fixture.store).Ensure(ctx, fixture.request)
			return err
		},
		Recover: func(ctx context.Context, fixture *volumeRecoveryFixture) error {
			_, err := NewService(fixture.store).Ensure(ctx, fixture.request)
			return err
		},
		BeforeRecover: func(t *testing.T, fixture *volumeRecoveryFixture) { fixture.reopen(t) },
		Verify: func(t *testing.T, fixture *volumeRecoveryFixture) {
			volume, err := fixture.store.ResolveVolume(t.Context(), fixture.request.ID)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(volume.Path)
			if err != nil || volume.Phase != domain.VolumeReady || info.Size() != fixture.request.SizeBytes {
				t.Fatalf("recovered volume = %#v; file = %#v, %v", volume, info, err)
			}
		},
		WantPlan: []string{"register volume creation intent", "create volume storage directory", "create sparse volume block file", "update volume state"},
	})
}

func TestVolumeDeletionRecoversAfterEveryAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*volumeRecoveryFixture]{
		New: func(t *testing.T) *volumeRecoveryFixture {
			fixture := newVolumeRecoveryFixture(t)
			if _, err := NewService(fixture.store).Ensure(t.Context(), fixture.request); err != nil {
				t.Fatal(err)
			}
			return fixture
		},
		AttemptTimeout: 5 * time.Second,
		Run: func(ctx context.Context, fixture *volumeRecoveryFixture) error {
			_, err := NewService(fixture.store).Destroy(ctx, fixture.request.ID)
			return err
		},
		Recover: func(ctx context.Context, fixture *volumeRecoveryFixture) error {
			_, err := fixture.store.ResolveVolume(ctx, fixture.request.ID)
			if errors.Is(err, identifier.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			_, err = NewService(fixture.store).Destroy(ctx, fixture.request.ID)
			return err
		},
		BeforeRecover: func(t *testing.T, fixture *volumeRecoveryFixture) { fixture.reopen(t) },
		Verify: func(t *testing.T, fixture *volumeRecoveryFixture) {
			if _, err := fixture.store.ResolveVolume(t.Context(), fixture.request.ID); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("ResolveVolume after recovery error = %v", err)
			}
		},
		WantPlan: []string{"register volume deletion intent", "remove volume block storage", "remove volume state"},
	})
}
