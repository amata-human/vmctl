-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
DELETE FROM machine_boot_intents
WHERE machine_id IN (
  SELECT m.id FROM machines m
  JOIN power_operations p ON p.id=m.force_stop_id AND p.target_machine_id=m.id
  WHERE m.desired_state='stopped' AND p.action='ForceOff'
    AND p.status IN ('accepted','running')
);
-- +goose Down
-- Superseded boot requests cannot be reconstructed.
SELECT 1;
