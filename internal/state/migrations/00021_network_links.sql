-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE network_links (
    id TEXT PRIMARY KEY,
    network_id TEXT NOT NULL UNIQUE REFERENCES networks(id) ON DELETE CASCADE,
    external_interface TEXT NOT NULL UNIQUE,
    bridge TEXT NOT NULL UNIQUE,
    mtu INTEGER NOT NULL,
    owner_stack TEXT NOT NULL,
    desired_state TEXT NOT NULL CHECK (desired_state IN ('present', 'absent')),
    operation_state TEXT NOT NULL CHECK (operation_state IN ('ready', 'applying')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX network_links_created_at ON network_links(created_at, id);

-- +goose Down
DROP TABLE network_links;
