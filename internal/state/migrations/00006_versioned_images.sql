-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE image_versions (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    version INTEGER NOT NULL CHECK (version > 0),
    hash TEXT NOT NULL UNIQUE,
    disk_path TEXT NOT NULL,
    format TEXT NOT NULL,
    arch TEXT NOT NULL,
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    ssh_user TEXT NOT NULL,
    probes_json TEXT,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    content_digest TEXT NOT NULL DEFAULT '',
    managed INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1)),
    created_at TEXT NOT NULL,
    UNIQUE (name, version)
);
CREATE INDEX image_versions_created_at ON image_versions(created_at, id);
CREATE INDEX image_versions_name ON image_versions(name, version);
CREATE TABLE image_tags (
    name TEXT PRIMARY KEY,
    version_id TEXT NOT NULL REFERENCES image_versions(id) ON DELETE RESTRICT,
    updated_at TEXT NOT NULL
);
CREATE INDEX image_tags_version_id ON image_tags(version_id);
INSERT INTO image_versions (
    id, name, version, hash, disk_path, format, arch, cpus, memory_mib,
    boot_once_network, ssh_user, probes_json, created_at
)
SELECT id, tag, 1, id, disk_path, format, arch, cpus, memory_mib,
       boot_once_network, ssh_user, probes_json, created_at FROM images;
INSERT INTO image_tags (name, version_id, updated_at)
SELECT tag, id, created_at FROM images;
ALTER TABLE machines ADD COLUMN backing_image_id TEXT
    REFERENCES image_versions(id) ON DELETE RESTRICT;
ALTER TABLE machines ADD COLUMN backing_image_hash TEXT NOT NULL DEFAULT '';
UPDATE machines SET
    backing_image_id = (SELECT version_id FROM image_tags WHERE name = machines.image),
    backing_image_hash = coalesce((
        SELECT v.hash FROM image_tags t JOIN image_versions v ON v.id = t.version_id
        WHERE t.name = machines.image
    ), '')
WHERE image != '';
DROP TABLE images;

-- +goose Down
CREATE TABLE images (
    id TEXT PRIMARY KEY,
    tag TEXT NOT NULL UNIQUE,
    disk_path TEXT NOT NULL,
    format TEXT NOT NULL,
    arch TEXT NOT NULL,
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    ssh_user TEXT NOT NULL,
    probes_json TEXT,
    created_at TEXT NOT NULL
);
CREATE INDEX images_created_at ON images(created_at, id);
INSERT INTO images
SELECT v.id, t.name, v.disk_path, v.format, v.arch, v.cpus, v.memory_mib,
       v.boot_once_network, v.ssh_user, v.probes_json, v.created_at
FROM image_tags t JOIN image_versions v ON v.id = t.version_id;
ALTER TABLE machines DROP COLUMN backing_image_hash;
ALTER TABLE machines DROP COLUMN backing_image_id;
DROP TABLE image_tags;
DROP TABLE image_versions;
