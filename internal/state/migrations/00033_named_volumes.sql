-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE volumes (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    path TEXT NOT NULL UNIQUE,
    size_bytes INTEGER NOT NULL CHECK (size_bytes > 0),
    phase TEXT NOT NULL CHECK (phase IN ('creating', 'ready', 'deleting')),
    stack TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX volumes_created_at ON volumes(created_at, id);

CREATE TABLE machine_volume_attachments (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    volume_id TEXT NOT NULL UNIQUE REFERENCES volumes(id) ON DELETE RESTRICT,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    read_only INTEGER NOT NULL CHECK (read_only IN (0, 1)),
    PRIMARY KEY (machine_id, volume_id),
    UNIQUE (machine_id, ordinal)
);

-- +goose Down
DROP TABLE machine_volume_attachments;
DROP TABLE volumes;
