// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package image

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
)

type buildRecoveryFixture struct {
	store          *state.Store
	service        ImageService
	buildDirectory string
}

func newBuildRecoveryFixture(t *testing.T) buildRecoveryFixture {
	t.Helper()
	store := state.MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "built.qcow2")
	if err := os.WriteFile(source, []byte("deterministic built image"), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := imageBuilderFunc(func(ctx context.Context, _ string, _ map[string]string, _ *domain.Image, _ domain.ImageRecipe) (domain.Image, error) {
		return action.DoValue(ctx, "build VM image with Packer", func() (domain.Image, error) {
			return domain.Image{DiskPath: source, Format: "qcow2", Arch: "x86_64"}, nil
		})
	})
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) {
		return identity.Identity{PublicKey: "ssh-ed25519 recovery", PrivateKeyPath: "/keys/recovery"}, nil
	}
	service.newIdentifier = func() (string, error) { return testImageID, nil }
	service.now = func() time.Time { return time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC) }
	return buildRecoveryFixture{store: store, service: service, buildDirectory: testBuildDirectory(t, "recovery")}
}

func TestImageBuildRecoversAfterEveryDiscoveredAction(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[buildRecoveryFixture]{
		New:            newBuildRecoveryFixture,
		AttemptTimeout: 5 * time.Second,
		Run: func(ctx context.Context, fixture buildRecoveryFixture) error {
			_, err := fixture.service.Build(ctx, BuildRequest{Tag: "recovery/base", Directory: fixture.buildDirectory})
			return err
		},
		Verify: func(t *testing.T, fixture buildRecoveryFixture) {
			t.Helper()
			images, err := fixture.store.ListImages(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(images) != 1 || !images[0].Current || !images[0].Managed || images[0].Tag != "recovery/base" {
				t.Fatalf("images = %#v", images)
			}
			if _, err := os.Stat(images[0].DiskPath); err != nil {
				t.Fatalf("published image artifact: %v", err)
			}
		},
		WantPlan: []string{
			"build VM image with Packer",
			"create image storage directory",
			"create temporary image publication directory",
			"sync temporary image publication",
			"publish immutable image artifact",
			"sync published image storage",
			"add built image state",
		},
	})
}

func TestImageDeleteCompletesAfterCatalogRemovalAcknowledgementIsLost(t *testing.T) {
	fixture := newBuildRecoveryFixture(t)
	image, err := fixture.service.Build(t.Context(), BuildRequest{Tag: "recovery/base", Directory: fixture.buildDirectory})
	if err != nil {
		t.Fatal(err)
	}
	controller := recoverymatrix.NewInjector(recoverymatrix.Injection{Occurrence: 1, Phase: recoverymatrix.After})
	removed, err := fixture.service.Delete(action.WithController(t.Context(), controller), DeletionRequest{Target: image.Tag})
	if err != nil {
		t.Fatalf("Delete() error = %v; trace = %#v", err, controller.Events())
	}
	if len(removed) != 1 || removed[0].ID != image.ID {
		t.Fatalf("removed images = %#v", removed)
	}
	if _, err := os.Stat(image.DiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed image artifact remains: %v", err)
	}
	want := []string{"remove image state", "prune image artifact state", "remove managed image artifact"}
	if got := controller.Plan(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("deletion plan = %#v, want %#v", got, want)
	}
}
