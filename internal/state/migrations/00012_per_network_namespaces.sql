-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE networks ADD COLUMN namespace_pid INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machine_runtime_nics ADD COLUMN namespace_pid INTEGER NOT NULL DEFAULT 0;

-- Existing machine runtime namespace PIDs intentionally remain only in the
-- legacy machine_runtimes column. A single PID may represent several networks,
-- so adopting it into any network row would preserve the coupling this
-- migration removes. Running legacy machines must stop before their networks
-- receive isolated runtime namespaces.

-- +goose Down
ALTER TABLE machine_runtime_nics DROP COLUMN namespace_pid;
ALTER TABLE networks DROP COLUMN namespace_pid;
