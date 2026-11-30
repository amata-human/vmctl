-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
CREATE TABLE machine_firmware (
 machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
 image TEXT NOT NULL,
 digest TEXT NOT NULL
);
-- +goose Down
DROP TABLE machine_firmware;
