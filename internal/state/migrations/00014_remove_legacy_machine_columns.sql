-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
DROP INDEX IF EXISTS machines_network_mac_unique;
ALTER TABLE machines DROP COLUMN network_name;
ALTER TABLE machines DROP COLUMN mac;
ALTER TABLE machines DROP COLUMN ip;
ALTER TABLE machine_runtimes DROP COLUMN tap;

-- +goose Down
ALTER TABLE machines ADD COLUMN network_name TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN mac TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN ip TEXT NOT NULL DEFAULT '';
UPDATE machines
SET network_name = coalesce((
        SELECT network_name FROM machine_nics
        WHERE machine_nics.machine_id = machines.id AND ordinal = 0
    ), ''),
    mac = coalesce((
        SELECT mac FROM machine_nics
        WHERE machine_nics.machine_id = machines.id AND ordinal = 0
    ), ''),
    ip = coalesce((
        SELECT ip FROM machine_nics
        WHERE machine_nics.machine_id = machines.id AND ordinal = 0
    ), '');
CREATE UNIQUE INDEX machines_network_mac_unique
    ON machines(network_name, mac) WHERE mac != '';

ALTER TABLE machine_runtimes ADD COLUMN tap TEXT NOT NULL DEFAULT '';
UPDATE machine_runtimes
SET tap = coalesce((
    SELECT tap FROM machine_runtime_nics
    WHERE machine_runtime_nics.machine_id = machine_runtimes.machine_id AND ordinal = 0
), '');
