// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func (s *Store) RemoveImage(ctx context.Context, target string) ([]domain.Image, error) {
	return s.RemoveImageIf(ctx, target, nil)
}

// InspectImageRemoval resolves the exact image versions and dependent machines
// that removal would affect without mutating the catalog.
func (s *Store) InspectImageRemoval(ctx context.Context, target string) ([]domain.Image, []identifier.Candidate, error) {
	type result struct {
		images   []domain.Image
		blockers []identifier.Candidate
	}
	inspected, err := readStore(ctx, s, func(runner sqlRunner) (result, error) {
		images, err := listImages(ctx, runner)
		if err != nil {
			return result{}, err
		}
		machines, err := listMachines(ctx, runner)
		if err != nil {
			return result{}, err
		}
		removed, _, err := resolveImageRemoval(target, images)
		if err != nil {
			return result{}, err
		}
		return result{images: removed, blockers: imageRemovalBlockers(removed, machines)}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return inspected.images, inspected.blockers, nil
}

// RemoveImageIf repeats resolution and dependency inspection inside the write
// transaction, then invokes check before deleting any catalog record.
func (s *Store) RemoveImageIf(ctx context.Context, target string, check func([]domain.Image, []identifier.Candidate) error) ([]domain.Image, error) {
	var removed []domain.Image
	err := s.write(ctx, "remove image state", func(conn *sql.Conn) error {
		images, err := listImages(ctx, conn)
		if err != nil {
			return err
		}
		var deletingByName bool
		removed, deletingByName, err = resolveImageRemoval(target, images)
		if err != nil {
			return err
		}
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		blockers := imageRemovalBlockers(removed, machines)
		if check != nil {
			if err := check(removed, blockers); err != nil {
				return err
			}
		}
		if len(blockers) != 0 {
			return imageInUseDiagnostic(target, blockers)
		}
		deleteTagsSQL := `DELETE FROM image_tags
WHERE version_id IN (` + placeholders(len(removed)) + `)` // #nosec G202 -- placeholders emits only a fixed count of SQL parameter markers
		if _, err := conn.ExecContext(ctx, deleteTagsSQL, imageIDs(removed)...); err != nil {
			return fmt.Errorf("untag image %q: %w", target, err)
		}
		deleteVersionsSQL := `DELETE FROM image_versions
WHERE id IN (` + placeholders(len(removed)) + `)` // #nosec G202 -- placeholders emits only a fixed count of SQL parameter markers
		if _, err := conn.ExecContext(ctx, deleteVersionsSQL, imageIDs(removed)...); err != nil {
			return fmt.Errorf("remove image %q: %w", target, err)
		}
		if !deletingByName {
			names := make(map[string]struct{}, len(removed))
			for _, image := range removed {
				names[image.Tag] = struct{}{}
			}
			for name := range names {
				if _, err := conn.ExecContext(ctx, `INSERT INTO image_tags (name, version_id, updated_at)
SELECT name, id, created_at FROM image_versions WHERE name = ? ORDER BY version DESC LIMIT 1
				ON CONFLICT(name) DO UPDATE SET version_id = excluded.version_id, updated_at = excluded.updated_at`, name); err != nil {
					return fmt.Errorf("retag image %q: %w", name, err)
				}
			}
		}
		return nil
	})
	return removed, err
}

func (s *Store) PruneImages(ctx context.Context) ([]domain.Image, error) {
	return s.PruneImagesIf(ctx, nil)
}

// InspectImagePrune returns the exact unused non-current versions a prune
// would remove without mutating the catalog.
func (s *Store) InspectImagePrune(ctx context.Context) ([]domain.Image, error) {
	return s.InspectUnusedImagePrune(ctx, false)
}

// InspectUnusedImagePrune returns the exact unused versions a prune would
// remove. When all is true, current tags do not protect unused versions.
func (s *Store) InspectUnusedImagePrune(ctx context.Context, all bool) ([]domain.Image, error) {
	return readStore(ctx, s, func(runner sqlRunner) ([]domain.Image, error) {
		images, err := listImages(ctx, runner)
		if err != nil {
			return nil, err
		}
		machines, err := listMachines(ctx, runner)
		if err != nil {
			return nil, err
		}
		return prunableImages(images, machines, all), nil
	})
}

// PruneImagesIf repeats candidate inspection inside the write transaction and
// invokes check before deleting any version.
func (s *Store) PruneImagesIf(ctx context.Context, check func([]domain.Image) error) ([]domain.Image, error) {
	return s.PruneUnusedImagesIf(ctx, false, check)
}

// PruneUnusedImagesIf rechecks candidates inside the write transaction before
// removing their tags and versions. Machine references always protect versions.
func (s *Store) PruneUnusedImagesIf(ctx context.Context, all bool, check func([]domain.Image) error) ([]domain.Image, error) {
	var removed []domain.Image
	err := s.write(ctx, "prune image state", func(conn *sql.Conn) error {
		images, err := listImages(ctx, conn)
		if err != nil {
			return err
		}
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		removed = prunableImages(images, machines, all)
		if check != nil {
			if err := check(removed); err != nil {
				return err
			}
		}
		for _, image := range removed {
			if all {
				if _, err := conn.ExecContext(ctx, `DELETE FROM image_tags WHERE version_id = ?`, image.ID); err != nil {
					return fmt.Errorf("untag pruned image %q: %w", image.Tag, err)
				}
			}
			if _, err := conn.ExecContext(ctx, `DELETE FROM image_versions WHERE id = ?`, image.ID); err != nil {
				return fmt.Errorf("prune image %q: %w", image.Tag, err)
			}
		}
		return nil
	})
	return removed, err
}

func resolveImageRemoval(target string, images []domain.Image) ([]domain.Image, bool, error) {
	var removed []domain.Image
	for _, image := range images {
		if image.Tag == target {
			removed = append(removed, image)
		}
	}
	if len(removed) != 0 {
		return removed, true, nil
	}
	candidate, err := resolveImageVersionCandidate(target, images)
	if err != nil {
		return nil, false, err
	}
	for _, image := range images {
		if strings.TrimPrefix(strings.ToLower(image.Hash), "sha256:") == candidate.ID {
			removed = append(removed, image)
		}
	}
	return removed, false, nil
}

func imageRemovalBlockers(images []domain.Image, machines []domain.Machine) []identifier.Candidate {
	ids := make(map[string]struct{}, len(images))
	for _, image := range images {
		ids[image.ID] = struct{}{}
	}
	var blockers []identifier.Candidate
	for _, machine := range machines {
		if _, used := ids[machine.BackingImageID]; used {
			blockers = append(blockers, identifier.Candidate{ID: machine.ID, Name: machine.Name})
		}
	}
	sort.Slice(blockers, func(i, j int) bool { return blockers[i].Name < blockers[j].Name })
	return blockers
}

func imageInUseDiagnostic(target string, blockers []identifier.Candidate) error {
	cause := &ImageInUseError{Target: target, Machines: blockers}
	lines := make([]string, 0, len(blockers))
	for _, blocker := range blockers {
		lines = append(lines, fmt.Sprintf("%s  %s", shortReference(blocker.ID), blocker.Name))
	}
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "image cannot be removed while machines use it", Fields: []diagnostic.Field{{Label: "requested image", Value: target}, {Label: "dependent machines", Lines: lines}}, Hint: fmt.Sprintf("remove the machines first, or use 'vm rmi --force %s'", target), Cause: cause}
}

func prunableImages(images []domain.Image, machines []domain.Machine, all bool) []domain.Image {
	usedVersions := make(map[string]struct{}, len(machines))
	for _, machine := range machines {
		if machine.BackingImageID != "" {
			usedVersions[machine.BackingImageID] = struct{}{}
		}
	}
	var result []domain.Image
	for _, image := range images {
		if image.Current && !all {
			continue
		}
		if _, used := usedVersions[image.ID]; used {
			continue
		}
		result = append(result, image)
	}
	return result
}

func resolveImageVersionCandidate(target string, images []domain.Image) (identifier.Candidate, error) {
	target = strings.TrimPrefix(strings.ToLower(target), "sha256:")
	items := make([]identifier.Candidate, 0, len(images))
	seen := make(map[string]struct{}, len(images))
	for _, image := range images {
		hash := strings.TrimPrefix(strings.ToLower(image.Hash), "sha256:")
		if _, exists := seen[hash]; exists {
			continue
		}
		seen[hash] = struct{}{}
		items = append(items, identifier.Candidate{ID: hash, Name: fmt.Sprintf("%s:v%d", image.Tag, image.Version)})
	}
	return identifier.Resolve(target, items)
}

func imageIDs(images []domain.Image) []any {
	ids := make([]any, len(images))
	for index := range images {
		ids[index] = images[index].ID
	}
	return ids
}
