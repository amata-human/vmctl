-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
ALTER TABLE machines DROP COLUMN max_nic_slots;
ALTER TABLE machine_runtimes DROP COLUMN max_nic_slots;
CREATE TABLE machine_hardware (
 machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
 layout TEXT NOT NULL CHECK (json_valid(layout))
);
ALTER TABLE machine_runtimes ADD COLUMN hardware TEXT;
-- +goose Down
ALTER TABLE machine_runtimes DROP COLUMN hardware;
DROP TABLE machine_hardware;
ALTER TABLE machine_runtimes ADD COLUMN max_nic_slots INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN max_nic_slots INTEGER NOT NULL DEFAULT 8;
