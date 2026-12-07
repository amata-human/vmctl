-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
ALTER TABLE machines ADD COLUMN desired_state TEXT CHECK(desired_state IN ('running','stopped','frozen'));
ALTER TABLE machines ADD COLUMN last_reconciled_at TEXT;
UPDATE machines SET desired_state = COALESCE(
  (SELECT CASE WHEN leave_paused THEN 'frozen' ELSE 'running' END
   FROM machine_boot_intents WHERE machine_id = machines.id), NULLIF(state,''));
-- +goose Down
ALTER TABLE machines DROP COLUMN last_reconciled_at;
ALTER TABLE machines DROP COLUMN desired_state;
