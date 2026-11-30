-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_runtimes ADD COLUMN pid INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machine_runtimes ADD COLUMN process_start_time INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machine_runtimes ADD COLUMN host_boot_id TEXT NOT NULL DEFAULT '';
ALTER TABLE networks ADD COLUMN namespace_process_start_time INTEGER NOT NULL DEFAULT 0;
ALTER TABLE networks ADD COLUMN namespace_host_boot_id TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_runtimes DROP COLUMN supervisor_unit;
ALTER TABLE networks DROP COLUMN supervisor_unit;

-- +goose Down
ALTER TABLE machine_runtimes ADD COLUMN supervisor_unit TEXT NOT NULL DEFAULT '';
ALTER TABLE networks ADD COLUMN supervisor_unit TEXT NOT NULL DEFAULT '';
ALTER TABLE networks DROP COLUMN namespace_host_boot_id;
ALTER TABLE networks DROP COLUMN namespace_process_start_time;
ALTER TABLE machine_runtimes DROP COLUMN host_boot_id;
ALTER TABLE machine_runtimes DROP COLUMN process_start_time;
ALTER TABLE machine_runtimes DROP COLUMN pid;
