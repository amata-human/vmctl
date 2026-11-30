-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_restarts ADD COLUMN boot_once_network INTEGER NOT NULL DEFAULT 0 CHECK (boot_once_network IN (0, 1));
UPDATE machine_restarts
SET boot_once_network = (
    SELECT pending_boot_once_network
    FROM machines
    WHERE machines.id = machine_restarts.machine_id
);
UPDATE machines
SET pending_boot_once_network = 0
WHERE id IN (SELECT machine_id FROM machine_restarts);

-- +goose Down
UPDATE machines
SET pending_boot_once_network = 1
WHERE id IN (
    SELECT machine_id
    FROM machine_restarts
    WHERE boot_once_network = 1
);
ALTER TABLE machine_restarts DROP COLUMN boot_once_network;
