// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

type ImageInUseError struct {
	Target   string
	Machines []identifier.Candidate
}

func (e *ImageInUseError) Error() string {
	return fmt.Sprintf("%s: %q is referenced by %d machine(s)", ErrImageInUse, e.Target, len(e.Machines))
}

func (e *ImageInUseError) Unwrap() error { return ErrImageInUse }

func (s *Store) AddImage(ctx context.Context, image domain.Image) error {
	return s.write(ctx, "add image state", func(conn *sql.Conn) error {
		return addImageVersion(ctx, conn, image)
	})
}

// addBuiltImage repeats the legacy-image dependency guard in the same write
// transaction that publishes the new catalog version. CheckImageBuild remains
// the early, read-only preflight; this is the authoritative apply-time check.
func (s *Store) addBuiltImage(ctx context.Context, image domain.Image) error {
	return s.write(ctx, "add built image state", func(conn *sql.Conn) error {
		images, err := listImages(ctx, conn)
		if err != nil {
			return err
		}
		machines, err := listMachines(ctx, conn)
		if err != nil {
			return err
		}
		if err := checkImageBuildSafety(image.Tag, images, machines); err != nil {
			return err
		}
		for _, existing := range images {
			if existing.ID != image.ID {
				continue
			}
			if existing.Tag == image.Tag && existing.Hash == image.Hash {
				return validateImageArtifactCollision(ctx, conn, image)
			}
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "image version identity is already in use",
				Fields: []diagnostic.Field{{Label: "image ID", Value: image.ID}, {Label: "requested image", Value: image.Tag}, {Label: "saved image", Value: existing.Tag}},
				Hint:   "retry with a new image build identity",
			}
		}
		return addImageVersion(ctx, conn, image)
	})
}

// AddImportedImage publishes one local name version without moving an existing
// name unless replace is explicit. It reports false for an idempotent import of
// the artifact already selected by that name.
func (s *Store) AddImportedImage(ctx context.Context, image domain.Image, replace bool) (bool, error) {
	added := false
	err := s.write(ctx, "add imported image state", func(conn *sql.Conn) error {
		if err := validateImageArtifactCollision(ctx, conn, image); err != nil {
			return err
		}
		var currentHash string
		err := conn.QueryRowContext(ctx, `SELECT v.artifact_hash
FROM image_tags t JOIN image_versions v ON v.id = t.version_id WHERE t.name = ?`, image.Tag).Scan(&currentHash)
		if err == nil {
			if currentHash == image.Hash {
				return nil
			}
			if !replace {
				return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "image name already points to a different artifact", Fields: []diagnostic.Field{{Label: "image", Value: image.Tag}, {Label: "current hash", Value: currentHash}, {Label: "imported hash", Value: image.Hash}}, Hint: fmt.Sprintf("use '--replace' to publish the import as the next version of %q", image.Tag)}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("inspect image name %q: %w", image.Tag, err)
		}
		// Version numbers belong to the local name's history, not the source
		// catalog or registry bundle. Allocate the next local version atomically.
		image.Version = 0
		if err := addImageVersion(ctx, conn, image); err != nil {
			return err
		}
		added = true
		return nil
	})
	return added, err
}

// TagImage atomically resolves source and advances target to the same immutable
// artifact. Reapplying a target that already selects the artifact is a no-op.
func (s *Store) TagImage(ctx context.Context, source, target, id string, createdAt time.Time) (domain.Image, error) {
	var tagged domain.Image
	err := s.write(ctx, "tag image state", func(conn *sql.Conn) error {
		images, err := listImages(ctx, conn)
		if err != nil {
			return err
		}
		resolved, err := resolveImageFromList(source, images)
		if err != nil {
			return err
		}
		for _, image := range images {
			if image.Tag == target && image.Current && image.Hash == resolved.Hash {
				tagged = image
				return nil
			}
		}
		tagged = resolved
		tagged.ID = id
		tagged.Tag = target
		tagged.Version = 0
		tagged.Current = true
		tagged.CreatedAt = createdAt
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) + 1
FROM image_versions WHERE name = ?`, target).Scan(&tagged.Version); err != nil {
			return fmt.Errorf("allocate image %q version: %w", target, err)
		}
		return addImageVersion(ctx, conn, tagged)
	})
	return tagged, err
}

func addImageVersion(ctx context.Context, conn *sql.Conn, image domain.Image) error {
	if image.Version == 0 {
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) + 1
FROM image_versions WHERE name = ?`, image.Tag).Scan(&image.Version); err != nil {
			return fmt.Errorf("allocate image %q version: %w", image.Tag, err)
		}
	}
	if image.Hash == "" {
		image.Hash = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(image.ID)))
	}
	if image.IdentityVersion == 0 {
		image.IdentityVersion = 1
	}
	if err := validateImageArtifactCollision(ctx, conn, image); err != nil {
		return err
	}
	if err := insertImage(ctx, conn, image); err != nil {
		return fmt.Errorf("add image %q: %w", image.Tag, err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO image_tags (name, version_id, updated_at)
VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET version_id = excluded.version_id,
updated_at = excluded.updated_at`, image.Tag, image.ID, formatTime(image.CreatedAt)); err != nil {
		return fmt.Errorf("tag image %q: %w", image.Tag, err)
	}
	return nil
}

func (s *Store) ListImages(ctx context.Context) ([]domain.Image, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Image, error) { return listImages(ctx, r) })
}

func (s *Store) ListImageArtifacts(ctx context.Context) ([]domain.Image, error) {
	return readStore(ctx, s, func(r sqlRunner) ([]domain.Image, error) { return listImageArtifacts(ctx, r) })
}

func listImageArtifacts(ctx context.Context, r sqlRunner) ([]domain.Image, error) {
	rows, err := r.QueryContext(ctx, `SELECT hash, disk_path, format, arch, cpu_model, cpus,
memory_mib, boot_once_network, ssh_user, probes_json, size_bytes, content_digest,
parent_hash, virtual_size_bytes, managed, identity_version
FROM image_artifacts ORDER BY hash`)
	if err != nil {
		return nil, fmt.Errorf("query image artifacts: %w", err)
	}
	var artifacts []domain.Image
	for rows.Next() {
		var artifact domain.Image
		var bootOnce, managed int
		var probes, parentHash sql.NullString
		if err := rows.Scan(&artifact.Hash, &artifact.DiskPath, &artifact.Format, &artifact.Arch,
			&artifact.CPUModel, &artifact.CPUs, &artifact.MemoryMiB, &bootOnce, &artifact.SSHUser, &probes,
			&artifact.SizeBytes, &artifact.ContentDigest, &parentHash, &artifact.VirtualSizeBytes,
			&managed, &artifact.IdentityVersion); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode image artifact row: %w", err)), rows)
		}
		artifact.BootOnceNetwork = bootOnce != 0
		artifact.Managed = managed != 0
		artifact.ParentHash = parentHash.String
		if err := decodeOptionalJSON(probes, &artifact.Probes); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode image artifact %q probes: %w", artifact.Hash, err)), rows)
		}
		artifacts = append(artifacts, artifact)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close image artifact rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read image artifacts: %w", err)
	}
	return artifacts, nil
}

// ResolveImageChain returns immutable artifacts from the root through image.
func (s *Store) ResolveImageChain(ctx context.Context, image domain.Image) ([]domain.Image, error) {
	artifacts, err := s.ListImageArtifacts(ctx)
	if err != nil {
		return nil, err
	}
	byHash := make(map[string]domain.Image, len(artifacts))
	for _, artifact := range artifacts {
		byHash[artifact.Hash] = artifact
	}
	current := image.Hash
	seen := make(map[string]struct{}, len(artifacts))
	chain := make([]domain.Image, 0, 1)
	for current != "" {
		if _, duplicate := seen[current]; duplicate {
			return nil, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "image layer chain contains a cycle", Fields: []diagnostic.Field{{Label: "image hash", Value: image.Hash}, {Label: "repeated parent", Value: current}}, Hint: "preserve the state database and inspect the image artifact references"}
		}
		seen[current] = struct{}{}
		artifact, found := byHash[current]
		if !found {
			return nil, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "image layer parent record is missing", Fields: []diagnostic.Field{{Label: "image hash", Value: image.Hash}, {Label: "missing artifact", Value: current}}, Hint: "restore the image artifact state or pull the image again"}
		}
		chain = append(chain, artifact)
		current = artifact.ParentHash
	}
	for left, right := 0, len(chain)-1; left < right; left, right = left+1, right-1 {
		chain[left], chain[right] = chain[right], chain[left]
	}
	return chain, nil
}

func (s *Store) ResolveImage(ctx context.Context, target string) (domain.Image, error) {
	images, err := s.ListImages(ctx)
	if err != nil {
		return domain.Image{}, err
	}
	return resolveImageFromList(target, images)
}

func resolveImageFromList(target string, images []domain.Image) (domain.Image, error) {
	for _, image := range images {
		if image.Tag == target && image.Current {
			return image, nil
		}
	}
	candidate, err := resolveImageVersionCandidate(target, images)
	if err != nil {
		return domain.Image{}, resourceLookupError("image", target, "hash", "image list", err)
	}
	var matches []domain.Image
	for _, image := range images {
		if strings.TrimPrefix(strings.ToLower(image.Hash), "sha256:") == candidate.ID {
			matches = append(matches, image)
		}
	}
	if len(matches) != 0 {
		sort.SliceStable(matches, func(i, j int) bool {
			if matches[i].Current != matches[j].Current {
				return matches[i].Current
			}
			if !matches[i].CreatedAt.Equal(matches[j].CreatedAt) {
				return matches[i].CreatedAt.After(matches[j].CreatedAt)
			}
			return matches[i].Version > matches[j].Version
		})
		return matches[0], nil
	}
	return domain.Image{}, resourceLookupError("image", target, "hash", "image list", identifier.ErrNotFound)
}

// CheckImageBuild prevents a legacy, externally-owned artifact from being
// overwritten by a builder while an existing machine still depends on it.
func (s *Store) CheckImageBuild(ctx context.Context, name string) error {
	images, err := s.ListImages(ctx)
	if err != nil {
		return err
	}
	machines, err := s.List(ctx)
	if err != nil {
		return err
	}
	return checkImageBuildSafety(name, images, machines)
}

func checkImageBuildSafety(name string, images []domain.Image, machines []domain.Machine) error {
	legacy := make(map[string]domain.Image)
	for _, image := range images {
		if !image.Managed {
			legacy[image.ID] = image
		}
	}
	for _, machine := range machines {
		if image, used := legacy[machine.BackingImageID]; used {
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "image cannot be built while a machine uses a legacy image",
				Fields: []diagnostic.Field{
					{Label: "requested image", Value: name}, {Label: "dependent machine", Value: machine.Name},
					{Label: "legacy image", Value: image.Tag}, {Label: "legacy version", Value: fmt.Sprint(image.Version)},
					{Label: "legacy artifact", Value: image.DiskPath},
				},
				Hint: "destroy the machine before building the image",
			}
		}
	}
	return nil
}
