-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_runtimes ADD COLUMN generation TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE machine_runtimes ADD COLUMN phase TEXT NOT NULL DEFAULT 'running'
    CHECK (phase IN ('prepared', 'launching', 'running', 'cleaning', 'orphaned'));
UPDATE machine_runtimes
SET phase = 'launching'
WHERE machine_id IN (SELECT id FROM machines WHERE state = 'stopped');

-- +goose Down
ALTER TABLE machine_runtimes DROP COLUMN phase;
ALTER TABLE machine_runtimes DROP COLUMN generation;
