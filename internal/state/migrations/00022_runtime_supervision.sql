-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_runtimes ADD COLUMN supervisor_unit TEXT NOT NULL DEFAULT '';
ALTER TABLE networks ADD COLUMN supervisor_unit TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE networks DROP COLUMN supervisor_unit;
ALTER TABLE machine_runtimes DROP COLUMN supervisor_unit;
