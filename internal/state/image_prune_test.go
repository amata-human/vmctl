// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func TestPruneUnusedImagesPreservesMachinePins(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(map[bool]string{false: "old versions", true: "all unused"}[all], func(t *testing.T) {
			store := MustNew(t.TempDir())
			images := []domain.Image{
				{ID: "unused-old", Tag: "unused"},
				{ID: "unused-current", Tag: "unused"},
				{ID: "stopped-old", Tag: "stopped"},
				{ID: "stopped-current", Tag: "stopped"},
				{ID: "running-current", Tag: "running"},
			}
			for _, image := range images {
				image.DiskPath = filepath.Join(store.Dir(), image.ID+".qcow2")
				if err := store.AddImage(t.Context(), image); err != nil {
					t.Fatal(err)
				}
			}
			for _, machine := range []domain.Machine{
				{ID: "stopped-machine", Name: "stopped-machine", BackingImageID: "stopped-old", State: domain.MachineStopped},
				{ID: "running-machine", Name: "running-machine", BackingImageID: "running-current", State: domain.MachineRunning},
			} {
				if err := store.Add(t.Context(), machine); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{"unused-old"}
			if all {
				want = []string{"stopped-current", "unused-current", "unused-old"}
			}
			inspected, err := store.InspectUnusedImagePrune(t.Context(), all)
			if err != nil {
				t.Fatal(err)
			}
			if got := sortedImageIDs(inspected); !reflect.DeepEqual(got, want) {
				t.Fatalf("candidates = %v, want %v", got, want)
			}
			var checked bool
			removed, err := store.PruneUnusedImagesIf(t.Context(), all, func(current []domain.Image) error {
				checked = true
				if !reflect.DeepEqual(current, inspected) {
					t.Errorf("transaction candidates = %#v, inspected %#v", current, inspected)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !checked || !reflect.DeepEqual(sortedImageIDs(removed), want) {
				t.Fatalf("pruned = %#v, check called = %t", removed, checked)
			}
			remaining, err := store.ListImages(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := sortedImageIDs(remaining); !slices.Contains(got, "stopped-old") || !slices.Contains(got, "running-current") {
				t.Fatalf("machine-pinned versions missing: %v", got)
			}
			_, err = store.ResolveImage(t.Context(), "unused")
			if all && !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("unused current tag remains: %v", err)
			}
			if !all && err != nil {
				t.Fatalf("current tag was pruned: %v", err)
			}
		})
	}
}

func TestPruneUnusedImagesChecksBeforeRemovingAnyTags(t *testing.T) {
	store := MustNew(t.TempDir())
	if err := store.AddImage(t.Context(), domain.Image{ID: "unused", Tag: "unused", DiskPath: "/unused.qcow2"}); err != nil {
		t.Fatal(err)
	}
	// Catalog versions may have additional tag references. Pruning all unused
	// versions must remove those references in the same guarded transaction.
	if err := store.write(t.Context(), "add extra tag", func(conn *sql.Conn) error {
		_, err := conn.ExecContext(t.Context(), `INSERT INTO image_tags (name, version_id, updated_at) VALUES (?, ?, ?)`, "alias", "unused", formatTime(time.Now()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("catalog changed")
	if _, err := store.PruneUnusedImagesIf(t.Context(), true, func([]domain.Image) error { return rejected }); !errors.Is(err, rejected) {
		t.Fatalf("guard error = %v", err)
	}
	countTags := func() int {
		t.Helper()
		count, err := readStore(t.Context(), store, func(runner sqlRunner) (int, error) {
			var count int
			err := runner.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM image_tags WHERE version_id = ?`, "unused").Scan(&count)
			return count, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := countTags(); count != 2 {
		t.Fatalf("rejected prune left %d tags, want 2", count)
	}
	removed, err := store.PruneUnusedImagesIf(t.Context(), true, nil)
	if err != nil || len(removed) != 1 || removed[0].ID != "unused" {
		t.Fatalf("pruned = %#v, %v", removed, err)
	}
	if count := countTags(); count != 0 {
		t.Fatalf("prune left %d tags, want 0", count)
	}
}

func sortedImageIDs(images []domain.Image) []string {
	ids := make([]string, len(images))
	for index, image := range images {
		ids[index] = image.ID
	}
	slices.Sort(ids)
	return ids
}
