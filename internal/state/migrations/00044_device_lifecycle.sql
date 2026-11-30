-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_device_bindings ADD COLUMN lifecycle TEXT NOT NULL DEFAULT '[]';
ALTER TABLE virtual_devices ADD COLUMN lifecycle_epoch TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE virtual_devices DROP COLUMN lifecycle_epoch;
ALTER TABLE machine_device_bindings DROP COLUMN lifecycle;
