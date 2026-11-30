-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE power_bindings (
    bmc_machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    target_machine_id TEXT NOT NULL UNIQUE REFERENCES machines(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK (bmc_machine_id != target_machine_id)
);

-- +goose Down
DROP TABLE power_bindings;
