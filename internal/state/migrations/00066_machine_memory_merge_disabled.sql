-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
CREATE TABLE machine_memory_merge_disabled (
 machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE
);
-- +goose Down
DROP TABLE machine_memory_merge_disabled;
