-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE power_operations ADD COLUMN initial_runtime_generation TEXT;

-- +goose Down
ALTER TABLE power_operations DROP COLUMN initial_runtime_generation;
