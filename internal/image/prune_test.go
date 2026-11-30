// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestImageServicePruneReturnsCommittedVersionsOnArtifactCleanupFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	image := addLegacyImage(t, store, testImageID, "unused", filepath.Join(t.TempDir(), "unused.qcow2"))
	removeErr := errors.New("artifact removal failed")
	service := NewImageService(store, nil, nil)
	service.remove = func(string) error { return removeErr }

	removed, err := service.PruneUnused(t.Context(), true)
	if !errors.Is(err, removeErr) {
		t.Fatalf("PruneUnused() error = %v, want artifact removal cause", err)
	}
	if len(removed) != 1 || removed[0].ID != image.ID {
		t.Fatalf("committed removals = %#v, want %s", removed, image.ID)
	}
	want := fmt.Sprintf("image version was pruned but its artifact could not be removed\n  image: unused\n  version: %d\n  hash: %s\n  orphaned path: %s\n  hint: inspect and remove the orphaned directory manually", image.Version, image.Hash, image.DiskPath)
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if _, err := store.ResolveImage(t.Context(), image.Tag); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("committed image removal is missing: %v", err)
	}
	if _, err := os.Stat(image.DiskPath); err != nil {
		t.Fatalf("failed artifact removal unexpectedly changed the disk: %v", err)
	}
}

func TestImageServicePruneAllPreservesReferencedArtifactAncestors(t *testing.T) {
	store := state.MustNew(t.TempDir())
	publish := func(id, parent string) domain.Image {
		t.Helper()
		path := filepath.Join(t.TempDir(), id+".qcow2")
		if err := os.WriteFile(path, []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
		published, err := store.PublishImage(t.Context(), domain.Image{
			ID: id, Tag: id, DiskPath: path, Format: "qcow2", Arch: "x86_64",
			ParentHash: parent, VirtualSizeBytes: 8 << 30, CreatedAt: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return published
	}
	root := publish("root-version", "")
	child := publish("child-version", root.Hash)
	unused := publish("unused-version", "")
	if err := store.Add(t.Context(), domain.Machine{
		ID: testMachineID, Name: "stopped-child", Image: child.Tag,
		BackingImageID: child.ID, BackingImageHash: child.Hash, State: domain.MachineStopped,
	}); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, nil)
	removed, err := service.PruneUnused(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 {
		t.Fatalf("pruned versions = %#v, want unused and root catalog versions", removed)
	}
	for _, image := range []domain.Image{root, child} {
		if _, err := os.Stat(image.DiskPath); err != nil {
			t.Fatalf("required artifact %s was removed: %v", image.Tag, err)
		}
	}
	if _, err := os.Stat(unused.DiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unused artifact remains: %v", err)
	}
	if _, err := store.ResolveImage(t.Context(), root.Tag); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("unused ancestor tag remains: %v", err)
	}
	chain, err := store.ResolveImageChain(t.Context(), child)
	if err != nil || len(chain) != 2 || chain[0].Hash != root.Hash || chain[1].Hash != child.Hash {
		t.Fatalf("machine backing chain = %#v, %v", chain, err)
	}
	if remaining, err := store.ListImages(t.Context()); err != nil || len(remaining) != 1 || remaining[0].ID != child.ID {
		t.Fatalf("remaining versions = %#v, %v", remaining, err)
	}
}

func TestImageServicePruneRejectsChangedCandidates(t *testing.T) {
	for _, all := range []bool{false, true} {
		for _, change := range []string{"machine pin", "new version"} {
			t.Run(map[bool]string{false: "old versions", true: "all unused"}[all]+"/"+change, func(t *testing.T) {
				base := state.MustNew(t.TempDir())
				first := addLegacyImage(t, base, testImageID, "base", filepath.Join(t.TempDir(), "first.qcow2"))
				second := addLegacyImage(t, base, "second-version", "base", filepath.Join(t.TempDir(), "second.qcow2"))
				store := &racingPruneStore{Store: base, beforePrune: func(ctx context.Context) error {
					if change == "machine pin" {
						return base.Add(ctx, domain.Machine{
							ID: testMachineID, Name: "late-node", Image: first.Tag,
							BackingImageID: first.ID, BackingImageHash: first.Hash, State: domain.MachineStopped,
						})
					}
					return base.AddImage(ctx, domain.Image{ID: "third-version", Tag: "base", DiskPath: "/third.qcow2"})
				}}
				service := NewImageService(store, nil, nil)
				_, err := service.PruneUnused(t.Context(), all)
				if !errors.Is(err, ErrImageChanged) {
					t.Fatalf("PruneUnused() error = %v, want catalog change", err)
				}
				want := "image catalog changed during the operation\n  image: unused versions\n  change: prunable image versions changed\n  hint: inspect the image catalog and retry the operation"
				if err.Error() != want {
					t.Fatalf("error = %q, want %q", err.Error(), want)
				}
				for _, image := range []domain.Image{first, second} {
					if _, err := os.Stat(image.DiskPath); err != nil {
						t.Fatalf("raced artifact was removed: %v", err)
					}
					if _, err := base.ResolveImage(t.Context(), image.Hash); err != nil {
						t.Fatalf("raced version was removed: %v", err)
					}
				}
			})
		}
	}
}

type racingPruneStore struct {
	*state.Store
	beforePrune func(context.Context) error
}

func (s *racingPruneStore) PruneUnusedImagesIf(ctx context.Context, all bool, check func([]domain.Image) error) ([]domain.Image, error) {
	if err := s.beforePrune(ctx); err != nil {
		return nil, err
	}
	return s.Store.PruneUnusedImagesIf(ctx, all, check)
}
