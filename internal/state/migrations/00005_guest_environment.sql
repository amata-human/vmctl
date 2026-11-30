-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machines ADD COLUMN config_drive_path TEXT NOT NULL DEFAULT '';

CREATE TABLE machine_environment (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    value TEXT NOT NULL,
    PRIMARY KEY (machine_id, name)
);

-- +goose Down
DROP TABLE machine_environment;
ALTER TABLE machines DROP COLUMN config_drive_path;
