// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/state"
)

type publicationRecordingStore struct {
	*state.Store
	publicationAttempted bool
}

func (s *publicationRecordingStore) PublishImage(ctx context.Context, image domain.Image) (domain.Image, error) {
	s.publicationAttempted = true
	return s.Store.PublishImage(ctx, image)
}

func TestImageBuildDoesNotPublishBuilderResultAfterCancellation(t *testing.T) {
	store := &publicationRecordingStore{Store: state.MustNew(t.TempDir())}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	source := filepath.Join(t.TempDir(), "built.qcow2")
	if err := os.WriteFile(source, []byte("completed builder output"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	builder := imageBuilderFunc(func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
		cancel()
		return domain.Image{DiskPath: source, Format: "qcow2", Arch: "x86_64"}, nil
	})
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) {
		return identity.Identity{PublicKey: "ssh-ed25519 public", PrivateKeyPath: "/keys/private"}, nil
	}
	service.newIdentifier = func() (string, error) { return testImageID, nil }
	_, err := service.Build(ctx, BuildRequest{Tag: "canceled/base", Directory: testBuildDirectory(t, "recipe")})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Build error = %v, want cancellation", err)
	}
	if store.publicationAttempted {
		t.Fatal("canceled builder result entered image publication")
	}
	want := "image build failed\n  phase: publish image\n  failure bundle: <failure-bundle>\n  system error: context canceled"
	if got := normalizedImageBuildFailure(t, err, "publish image"); got != want {
		t.Fatalf("cancellation diagnostic = %q, want %q", got, want)
	}
	path := imageBuildFailureField(t, diagnostic.Primary(err), "failure bundle")
	contents, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, detail := range []string{"phase: publish image", "context canceled"} {
		if !strings.Contains(string(contents), detail) {
			t.Fatalf("canceled build bundle omits %q: %s", detail, contents)
		}
	}
	images, listErr := store.ListImages(t.Context())
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(images) != 0 {
		t.Fatalf("images after canceled build = %#v, want no published image", images)
	}
}
