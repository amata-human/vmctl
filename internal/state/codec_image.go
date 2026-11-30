// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func listImages(ctx context.Context, r sqlRunner) ([]domain.Image, error) {
	rows, err := r.QueryContext(ctx, `SELECT v.id, v.name, v.version, a.hash,
a.disk_path, a.format, a.arch, a.cpu_model, a.cpus, a.memory_mib, a.boot_once_network, a.ssh_user,
	a.probes_json, a.size_bytes, a.content_digest, a.parent_hash, a.virtual_size_bytes,
	a.managed, a.identity_version, v.build_input_json, v.created_at,
CASE WHEN t.version_id = v.id THEN 1 ELSE 0 END
FROM image_versions v JOIN image_artifacts a ON a.hash = v.artifact_hash
LEFT JOIN image_tags t ON t.name = v.name
ORDER BY v.name, v.version`)
	if err != nil {
		return nil, fmt.Errorf("query images: %w", err)
	}
	var images []domain.Image
	for rows.Next() {
		var image domain.Image
		var bootOnce, managed, current int
		var probes, parentHash, buildInput sql.NullString
		var createdAt string
		if err := rows.Scan(&image.ID, &image.Tag, &image.Version, &image.Hash, &image.DiskPath,
			&image.Format, &image.Arch, &image.CPUModel, &image.CPUs, &image.MemoryMiB, &bootOnce,
			&image.SSHUser, &probes, &image.SizeBytes, &image.ContentDigest, &parentHash,
			&image.VirtualSizeBytes, &managed,
			&image.IdentityVersion, &buildInput, &createdAt, &current); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode image row: %w", err)), rows)
		}
		image.BootOnceNetwork = bootOnce != 0
		image.Managed = managed != 0
		image.ParentHash = parentHash.String
		image.Current = current != 0
		if err := decodeOptionalJSON(probes, &image.Probes); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode probes for image %q: %w", image.Tag, err)), rows)
		}
		if err := decodeOptionalJSON(buildInput, &image.BuildInput); err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode build inputs for image %q: %w", image.Tag, err)), rows)
		}
		if image.BuildInput != nil {
			if err := buildinput.Validate(*image.BuildInput); err != nil {
				return nil, closeRows(stateDecodeError(fmt.Errorf("validate build inputs for image %q: %w", image.Tag, err)), rows)
			}
		}
		image.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, closeRows(stateDecodeError(fmt.Errorf("decode image %q creation time: %w", image.Tag, err)), rows)
		}
		images = append(images, image)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close image rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read images: %w", err)
	}
	return images, nil
}

func insertImage(ctx context.Context, r sqlRunner, image domain.Image) error {
	if err := insertImageArtifact(ctx, r, image); err != nil {
		return err
	}
	probes, err := encodeOptionalJSON(image.Probes)
	if err != nil {
		return err
	}
	buildInput, err := encodeOptionalJSON(image.BuildInput)
	if err != nil {
		return err
	}
	versionKey := image.ID
	_, err = r.ExecContext(ctx, `INSERT INTO image_versions (
id, name, version, hash, disk_path, format, arch, cpus, memory_mib, boot_once_network,
ssh_user, probes_json, size_bytes, content_digest, managed, created_at, artifact_hash, build_input_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, image.ID, image.Tag,
		image.Version, versionKey, image.DiskPath, image.Format, image.Arch, image.CPUs,
		image.MemoryMiB, boolInt(image.BootOnceNetwork), image.SSHUser, probes,
		image.SizeBytes, image.ContentDigest, boolInt(image.Managed), formatTime(image.CreatedAt), image.Hash, buildInput)
	return err
}

func insertImageArtifact(ctx context.Context, r sqlRunner, image domain.Image) error {
	probes, err := encodeOptionalJSON(image.Probes)
	if err != nil {
		return err
	}
	if _, err = r.ExecContext(ctx, `INSERT INTO image_artifacts (
hash, disk_path, format, arch, cpu_model, cpus, memory_mib, boot_once_network, ssh_user,
	probes_json, size_bytes, content_digest, parent_hash, virtual_size_bytes,
	managed, identity_version
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(hash) DO NOTHING`,
		image.Hash, image.DiskPath, image.Format, image.Arch, image.CPUModel, image.CPUs, image.MemoryMiB,
		boolInt(image.BootOnceNetwork), image.SSHUser, probes, image.SizeBytes,
		image.ContentDigest, nullString(image.ParentHash), image.VirtualSizeBytes,
		boolInt(image.Managed), image.IdentityVersion); err != nil {
		return err
	}
	return nil
}
