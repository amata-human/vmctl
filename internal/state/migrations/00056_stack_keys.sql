-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
CREATE TABLE keys (
    id TEXT PRIMARY KEY,
    seed BLOB NOT NULL CHECK(length(seed) = 32)
);
ALTER TABLE stack_registrations ADD COLUMN ssh_key_id TEXT REFERENCES keys(id);
-- +goose Down
ALTER TABLE stack_registrations DROP COLUMN ssh_key_id;
DROP TABLE keys;
