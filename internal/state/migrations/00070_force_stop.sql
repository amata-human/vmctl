-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
ALTER TABLE machines ADD COLUMN force_stop_id TEXT;
UPDATE machines SET desired_state='stopped', force_stop_id=(
  SELECT id FROM power_operations WHERE target_machine_id=machines.id
    AND action='ForceOff' AND status IN ('accepted','running')
) WHERE EXISTS (SELECT 1 FROM power_operations WHERE target_machine_id=machines.id
  AND action='ForceOff' AND status IN ('accepted','running'));
-- +goose Down
ALTER TABLE machines DROP COLUMN force_stop_id;
