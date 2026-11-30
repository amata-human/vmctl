-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE power_operations (
    id TEXT PRIMARY KEY,
    source_bmc_machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    target_machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    action TEXT NOT NULL CHECK (action IN (
        'On', 'ForceOn', 'ForceOff', 'GracefulShutdown',
        'GracefulRestart', 'ForceRestart', 'PowerCycle', 'ACPowerCycle'
    )),
    status TEXT NOT NULL CHECK (status IN (
        'accepted', 'running', 'succeeded', 'failed', 'canceled', 'superseded'
    )),
    phase TEXT,
    retry_of_operation_id TEXT REFERENCES power_operations(id),
    superseded_by_operation_id TEXT REFERENCES power_operations(id),
    failure_code TEXT,
    failure_summary TEXT,
    recommended_action TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK ((status = 'failed') = (failure_code IS NOT NULL AND failure_summary IS NOT NULL)),
    CHECK (recommended_action IS NULL OR recommended_action IN (
        'On', 'ForceOn', 'ForceOff', 'GracefulShutdown',
        'GracefulRestart', 'ForceRestart', 'PowerCycle', 'ACPowerCycle'
    ))
);
CREATE UNIQUE INDEX power_operations_one_active_target
ON power_operations(target_machine_id)
WHERE status IN ('accepted', 'running');
CREATE INDEX power_operations_target_history
ON power_operations(target_machine_id, created_at DESC, id DESC);

-- +goose Down
DROP TABLE power_operations;
