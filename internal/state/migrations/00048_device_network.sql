-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_nics ADD COLUMN native_device TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE machine_nics DROP COLUMN native_device;
