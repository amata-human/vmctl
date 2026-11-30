-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_restarts ADD COLUMN power_operation_id TEXT;
UPDATE machine_restarts SET power_operation_id = (
    SELECT id FROM power_operations WHERE target_machine_id = machine_restarts.machine_id
    AND status IN ('accepted', 'running')
);

-- +goose Down
ALTER TABLE machine_restarts DROP COLUMN power_operation_id;
