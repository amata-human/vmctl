// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func validateImageArtifactCollision(ctx context.Context, conn *sql.Conn, image domain.Image) error {
	var existing domain.Image
	var bootOnce, managed int
	var probes, parentHash sql.NullString
	err := conn.QueryRowContext(ctx, `SELECT disk_path, format, arch, cpu_model, cpus,
	memory_mib, boot_once_network, ssh_user, probes_json, size_bytes, content_digest,
	parent_hash, virtual_size_bytes, managed, identity_version
	FROM image_artifacts WHERE hash = ?`, image.Hash).Scan(
		&existing.DiskPath, &existing.Format, &existing.Arch, &existing.CPUModel, &existing.CPUs,
		&existing.MemoryMiB, &bootOnce, &existing.SSHUser, &probes, &existing.SizeBytes,
		&existing.ContentDigest, &parentHash, &existing.VirtualSizeBytes, &managed,
		&existing.IdentityVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect image artifact %q: %w", image.Hash, err)
	}
	existing.BootOnceNetwork, existing.Managed = bootOnce != 0, managed != 0
	existing.ParentHash = parentHash.String
	if err := decodeOptionalJSON(probes, &existing.Probes); err != nil {
		return stateDecodeError(fmt.Errorf("decode image artifact %q probes: %w", image.Hash, err))
	}
	left, err := json.Marshal(struct {
		Format           string
		Arch             string
		CPUModel         string
		CPUs             int
		MemoryMiB        int
		BootOnceNetwork  bool
		SSHUser          string
		Probes           *domain.ProbeRegistration
		SizeBytes        int64
		ContentDigest    string
		ParentHash       string
		VirtualSizeBytes int64
		Managed          bool
		IdentityVersion  int
	}{image.Format, image.Arch, image.CPUModel, image.CPUs, image.MemoryMiB, image.BootOnceNetwork,
		image.SSHUser, image.Probes, image.SizeBytes, image.ContentDigest, image.ParentHash,
		image.VirtualSizeBytes, image.Managed, image.IdentityVersion})
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "image artifact identity could not be compared", Fields: []diagnostic.Field{{Label: "hash", Value: image.Hash}, {Label: "side", Value: "requested image"}}, Cause: err}
	}
	right, err := json.Marshal(struct {
		Format           string
		Arch             string
		CPUModel         string
		CPUs             int
		MemoryMiB        int
		BootOnceNetwork  bool
		SSHUser          string
		Probes           *domain.ProbeRegistration
		SizeBytes        int64
		ContentDigest    string
		ParentHash       string
		VirtualSizeBytes int64
		Managed          bool
		IdentityVersion  int
	}{existing.Format, existing.Arch, existing.CPUModel, existing.CPUs, existing.MemoryMiB, existing.BootOnceNetwork,
		existing.SSHUser, existing.Probes, existing.SizeBytes, existing.ContentDigest,
		existing.ParentHash, existing.VirtualSizeBytes, existing.Managed, existing.IdentityVersion})
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "image artifact identity could not be compared", Fields: []diagnostic.Field{{Label: "hash", Value: image.Hash}, {Label: "side", Value: "saved image"}}, Cause: err}
	}
	if string(left) != string(right) {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "image hash conflicts with different artifact metadata", Fields: []diagnostic.Field{{Label: "hash", Value: image.Hash}}, Hint: "preserve the existing artifact and inspect the import or build metadata"}
	}
	return nil
}

// PruneImageArtifacts removes unreferenced leaf artifacts, then repeats so an
// ancestor is removed after its last child. The returned records remain the
// authoritative list of filesystem artifacts that the image service may
// safely delete.
func (s *Store) PruneImageArtifacts(ctx context.Context) ([]domain.Image, error) {
	var removed []domain.Image
	err := s.write(ctx, "prune image artifact state", func(conn *sql.Conn) error {
		for {
			artifacts, err := listImageArtifacts(ctx, conn)
			if err != nil {
				return err
			}
			var leaves []domain.Image
			for _, artifact := range artifacts {
				var referenced int
				if err := conn.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM image_versions WHERE artifact_hash = ?
UNION ALL SELECT 1 FROM image_artifacts WHERE parent_hash = ?
)`, artifact.Hash, artifact.Hash).Scan(&referenced); err != nil {
					return fmt.Errorf("inspect image artifact %q references: %w", artifact.Hash, err)
				}
				if referenced == 0 {
					leaves = append(leaves, artifact)
				}
			}
			if len(leaves) == 0 {
				return nil
			}
			for _, artifact := range leaves {
				if _, err := conn.ExecContext(ctx, `DELETE FROM image_artifacts WHERE hash = ?`, artifact.Hash); err != nil {
					return fmt.Errorf("remove image artifact %q: %w", artifact.Hash, err)
				}
				removed = append(removed, artifact)
			}
		}
	})
	return removed, err
}
