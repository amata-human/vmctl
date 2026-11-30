-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE virtual_devices ADD COLUMN phase TEXT NOT NULL DEFAULT 'ready'
    CHECK (phase IN ('ready', 'deleting'));
CREATE TABLE stack_teardowns (
    stack TEXT PRIMARY KEY,
    plan TEXT NOT NULL
);

-- +goose Down
DROP TABLE stack_teardowns;
ALTER TABLE virtual_devices DROP COLUMN phase;
