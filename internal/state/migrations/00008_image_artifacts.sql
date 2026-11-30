-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE image_artifacts (
    hash TEXT PRIMARY KEY,
    disk_path TEXT NOT NULL,
    format TEXT NOT NULL,
    arch TEXT NOT NULL,
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    ssh_user TEXT NOT NULL,
    probes_json TEXT,
    size_bytes INTEGER NOT NULL,
    content_digest TEXT NOT NULL,
    managed INTEGER NOT NULL CHECK (managed IN (0, 1)),
    identity_version INTEGER NOT NULL CHECK (identity_version IN (1, 2))
);
INSERT INTO image_artifacts (
    hash, disk_path, format, arch, cpus, memory_mib, boot_once_network,
    ssh_user, probes_json, size_bytes, content_digest, managed, identity_version
)
SELECT hash, disk_path, format, arch, cpus, memory_mib, boot_once_network,
       ssh_user, probes_json, size_bytes, content_digest, managed, 1
FROM image_versions;
ALTER TABLE image_versions ADD COLUMN artifact_hash TEXT
    REFERENCES image_artifacts(hash) ON DELETE RESTRICT;
UPDATE image_versions SET artifact_hash = hash;
CREATE INDEX image_versions_artifact_hash ON image_versions(artifact_hash);

-- +goose Down
DROP INDEX image_versions_artifact_hash;
ALTER TABLE image_versions DROP COLUMN artifact_hash;
DROP TABLE image_artifacts;
