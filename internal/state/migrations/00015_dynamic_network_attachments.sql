-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machines ADD COLUMN max_nic_slots INTEGER NOT NULL DEFAULT 8;
UPDATE machines
SET max_nic_slots = CASE
    WHEN (SELECT count(*) FROM machine_nics WHERE machine_nics.machine_id = machines.id) > 8
    THEN (SELECT count(*) FROM machine_nics WHERE machine_nics.machine_id = machines.id)
    ELSE 8
END;

ALTER TABLE machine_nics ADD COLUMN attachment_id TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_nics ADD COLUMN slot INTEGER NOT NULL DEFAULT 0;
UPDATE machine_nics
SET attachment_id = CASE WHEN network_id != '' THEN network_id ELSE network_name END,
    slot = ordinal;
CREATE UNIQUE INDEX machine_nics_attachment_id_unique
    ON machine_nics(machine_id, attachment_id);
CREATE UNIQUE INDEX machine_nics_slot_unique
    ON machine_nics(machine_id, slot);

ALTER TABLE machine_runtimes ADD COLUMN network_topology_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machine_runtimes ADD COLUMN max_nic_slots INTEGER NOT NULL DEFAULT 0;

ALTER TABLE machine_runtime_nics ADD COLUMN attachment_id TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_runtime_nics ADD COLUMN slot INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machine_runtime_nics ADD COLUMN device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_runtime_nics ADD COLUMN netdev_id TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_runtime_nics ADD COLUMN phase TEXT NOT NULL DEFAULT 'attached';
UPDATE machine_runtime_nics
SET attachment_id = coalesce((
        SELECT attachment_id FROM machine_nics
        WHERE machine_nics.machine_id = machine_runtime_nics.machine_id
          AND machine_nics.ordinal = machine_runtime_nics.ordinal
    ), network_id),
    slot = coalesce((
        SELECT slot FROM machine_nics
        WHERE machine_nics.machine_id = machine_runtime_nics.machine_id
          AND machine_nics.ordinal = machine_runtime_nics.ordinal
    ), ordinal),
    device_id = 'nic-device-' || ordinal,
    netdev_id = 'nic-netdev-' || ordinal;
CREATE UNIQUE INDEX machine_runtime_nics_attachment_id_unique
    ON machine_runtime_nics(machine_id, attachment_id);
CREATE UNIQUE INDEX machine_runtime_nics_slot_unique
    ON machine_runtime_nics(machine_id, slot);

-- +goose Down
DROP INDEX machine_runtime_nics_slot_unique;
DROP INDEX machine_runtime_nics_attachment_id_unique;
ALTER TABLE machine_runtime_nics DROP COLUMN phase;
ALTER TABLE machine_runtime_nics DROP COLUMN netdev_id;
ALTER TABLE machine_runtime_nics DROP COLUMN device_id;
ALTER TABLE machine_runtime_nics DROP COLUMN slot;
ALTER TABLE machine_runtime_nics DROP COLUMN attachment_id;

ALTER TABLE machine_runtimes DROP COLUMN max_nic_slots;
ALTER TABLE machine_runtimes DROP COLUMN network_topology_version;

DROP INDEX machine_nics_slot_unique;
DROP INDEX machine_nics_attachment_id_unique;
ALTER TABLE machine_nics DROP COLUMN slot;
ALTER TABLE machine_nics DROP COLUMN attachment_id;
ALTER TABLE machines DROP COLUMN max_nic_slots;
