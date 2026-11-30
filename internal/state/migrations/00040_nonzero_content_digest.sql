-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;
CREATE TABLE image_artifacts_v40 (
    hash TEXT PRIMARY KEY,
    disk_path TEXT NOT NULL,
    format TEXT NOT NULL,
    arch TEXT NOT NULL,
    cpu_model TEXT NOT NULL DEFAULT '',
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    ssh_user TEXT NOT NULL,
    probes_json TEXT,
    size_bytes INTEGER NOT NULL,
    content_digest TEXT NOT NULL,
    managed INTEGER NOT NULL CHECK (managed IN (0, 1)),
    identity_version INTEGER NOT NULL CHECK (identity_version IN (1, 2, 3, 4, 5)),
    parent_hash TEXT REFERENCES image_artifacts_v40(hash) ON DELETE RESTRICT,
    virtual_size_bytes INTEGER NOT NULL DEFAULT 0 CHECK (virtual_size_bytes >= 0)
);
INSERT INTO image_artifacts_v40 (
    hash, disk_path, format, arch, cpu_model, cpus, memory_mib,
    boot_once_network, ssh_user, probes_json, size_bytes, content_digest,
    managed, identity_version, parent_hash, virtual_size_bytes
)
SELECT hash, disk_path, format, arch, cpu_model, cpus, memory_mib,
    boot_once_network, ssh_user, probes_json, size_bytes, content_digest,
    managed, identity_version, parent_hash, virtual_size_bytes
FROM image_artifacts;
DROP INDEX image_artifacts_parent_hash;
DROP TABLE image_artifacts;
ALTER TABLE image_artifacts_v40 RENAME TO image_artifacts;
CREATE INDEX image_artifacts_parent_hash ON image_artifacts(parent_hash);
COMMIT;
PRAGMA foreign_keys = ON;
PRAGMA foreign_key_check;

-- +goose Down
PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;
CREATE TABLE image_artifacts_v39 (
    hash TEXT PRIMARY KEY,
    disk_path TEXT NOT NULL,
    format TEXT NOT NULL,
    arch TEXT NOT NULL,
    cpu_model TEXT NOT NULL DEFAULT '',
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    ssh_user TEXT NOT NULL,
    probes_json TEXT,
    size_bytes INTEGER NOT NULL,
    content_digest TEXT NOT NULL,
    managed INTEGER NOT NULL CHECK (managed IN (0, 1)),
    identity_version INTEGER NOT NULL CHECK (identity_version IN (1, 2, 3, 4)),
    parent_hash TEXT REFERENCES image_artifacts_v39(hash) ON DELETE RESTRICT,
    virtual_size_bytes INTEGER NOT NULL DEFAULT 0 CHECK (virtual_size_bytes >= 0)
);
INSERT INTO image_artifacts_v39 (
    hash, disk_path, format, arch, cpu_model, cpus, memory_mib,
    boot_once_network, ssh_user, probes_json, size_bytes, content_digest,
    managed, identity_version, parent_hash, virtual_size_bytes
)
SELECT hash, disk_path, format, arch, cpu_model, cpus, memory_mib,
    boot_once_network, ssh_user, probes_json, size_bytes, content_digest,
    managed, identity_version, parent_hash, virtual_size_bytes
FROM image_artifacts;
DROP INDEX image_artifacts_parent_hash;
DROP TABLE image_artifacts;
ALTER TABLE image_artifacts_v39 RENAME TO image_artifacts;
CREATE INDEX image_artifacts_parent_hash ON image_artifacts(parent_hash);
COMMIT;
PRAGMA foreign_keys = ON;
PRAGMA foreign_key_check;
