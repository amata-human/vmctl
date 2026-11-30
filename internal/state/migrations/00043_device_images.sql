-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE virtual_devices ADD COLUMN image TEXT NOT NULL DEFAULT '';
ALTER TABLE virtual_devices ADD COLUMN image_digest TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE virtual_devices DROP COLUMN image_digest;
ALTER TABLE virtual_devices DROP COLUMN image;
