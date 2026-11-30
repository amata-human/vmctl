-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_nics ADD COLUMN link_down INTEGER NOT NULL DEFAULT 0 CHECK (link_down IN (0, 1));

-- +goose Down
ALTER TABLE machine_nics DROP COLUMN link_down;
