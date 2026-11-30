-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE networks ADD COLUMN forward_lldp INTEGER NOT NULL DEFAULT 0 CHECK (forward_lldp IN (0, 1));

-- +goose Down
ALTER TABLE networks DROP COLUMN forward_lldp;
