-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE network_exports (
    id TEXT PRIMARY KEY,
    network_id TEXT NOT NULL UNIQUE REFERENCES networks(id) ON DELETE CASCADE,
    host_interface TEXT NOT NULL UNIQUE,
    network_interface TEXT NOT NULL UNIQUE,
    host_mac TEXT NOT NULL UNIQUE,
    mtu INTEGER NOT NULL,
    desired_state TEXT NOT NULL CHECK (desired_state IN ('visible', 'hidden')),
    operation_state TEXT NOT NULL CHECK (operation_state IN ('ready', 'applying')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX network_exports_created_at ON network_exports(created_at, id);

-- +goose Down
DROP TABLE network_exports;
