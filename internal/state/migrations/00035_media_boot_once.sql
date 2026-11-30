-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
-- Do not reference media_volumes: a stale selection must remain diagnosable
-- after ejection, deletion, or a change to the BMC binding.
CREATE TABLE machine_media_boot (
    machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    pending_json TEXT,
    restart_json TEXT,
    attempt_json TEXT
);

-- +goose Down
DROP TABLE machine_media_boot;
