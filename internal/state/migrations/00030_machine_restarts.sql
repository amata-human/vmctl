-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE machine_restarts (
    machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    force INTEGER NOT NULL CHECK (force IN (0, 1)),
    accelerator TEXT NOT NULL CHECK (accelerator IN ('auto', 'kvm', 'tcg'))
);

-- +goose Down
DROP TABLE machine_restarts;
