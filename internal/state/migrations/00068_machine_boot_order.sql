-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
CREATE TABLE machine_boot_order (
 machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
 position INTEGER NOT NULL CHECK (position IN (0, 1)),
 source TEXT NOT NULL CHECK (source IN ('network', 'disk')),
 PRIMARY KEY (machine_id, position),
 UNIQUE (machine_id, source)
);
ALTER TABLE machine_boot_intents ADD COLUMN default_boot_order_json TEXT NOT NULL DEFAULT 'null';
-- +goose Down
ALTER TABLE machine_boot_intents DROP COLUMN default_boot_order_json;
DROP TABLE machine_boot_order;
