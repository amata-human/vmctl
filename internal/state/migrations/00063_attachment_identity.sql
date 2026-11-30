-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
-- Rebuild only to replace the old unconditional network-name uniqueness rule.
-- Existing rows retain their identity, ordinal, slot, MAC, and legacy marker.
CREATE TABLE machine_nics_named (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    network_id TEXT NOT NULL,
    network_name TEXT NOT NULL,
    mac TEXT NOT NULL,
    ip TEXT NOT NULL,
    attachment_id TEXT NOT NULL DEFAULT '',
    slot INTEGER NOT NULL DEFAULT 0,
    native_device TEXT NOT NULL DEFAULT '',
    attachment_name TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (machine_id, ordinal)
);
INSERT INTO machine_nics_named(machine_id,ordinal,network_id,network_name,mac,ip,attachment_id,slot,native_device)
    SELECT machine_id,ordinal,network_id,network_name,mac,ip,attachment_id,slot,native_device FROM machine_nics;
DROP TABLE machine_nics;
ALTER TABLE machine_nics_named RENAME TO machine_nics;
CREATE UNIQUE INDEX machine_nics_network_mac_unique ON machine_nics(network_name, mac) WHERE mac != '';
CREATE UNIQUE INDEX machine_nics_machine_mac_unique ON machine_nics(machine_id, mac) WHERE mac != '';
CREATE UNIQUE INDEX machine_nics_attachment_id_unique ON machine_nics(machine_id, attachment_id);
CREATE UNIQUE INDEX machine_nics_slot_unique ON machine_nics(machine_id, slot);
CREATE UNIQUE INDEX machine_nics_legacy_network_unique ON machine_nics(machine_id, network_name) WHERE attachment_name = '';
CREATE UNIQUE INDEX machine_nics_attachment_name ON machine_nics(machine_id, attachment_name)
    WHERE attachment_name != '';
ALTER TABLE machine_volume_attachments ADD COLUMN attachment_name TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_volume_attachments ADD COLUMN attachment_slot INTEGER CHECK (attachment_slot >= 0);
CREATE UNIQUE INDEX machine_volumes_attachment_name ON machine_volume_attachments(machine_id, attachment_name)
    WHERE attachment_name != '';
CREATE UNIQUE INDEX machine_volumes_attachment_slot ON machine_volume_attachments(machine_id, attachment_slot)
    WHERE attachment_slot IS NOT NULL;

-- +goose Down
DROP INDEX machine_volumes_attachment_slot;
DROP INDEX machine_volumes_attachment_name;
ALTER TABLE machine_volume_attachments DROP COLUMN attachment_slot;
ALTER TABLE machine_volume_attachments DROP COLUMN attachment_name;
-- Downgrade deliberately fails if named NICs cannot satisfy legacy uniqueness.
CREATE TABLE machine_nics_legacy (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    network_id TEXT NOT NULL,
    network_name TEXT NOT NULL,
    mac TEXT NOT NULL,
    ip TEXT NOT NULL,
    attachment_id TEXT NOT NULL DEFAULT '',
    slot INTEGER NOT NULL DEFAULT 0,
    native_device TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (machine_id, ordinal),
    UNIQUE (machine_id, network_name)
);
INSERT INTO machine_nics_legacy SELECT machine_id,ordinal,network_id,network_name,mac,ip,attachment_id,slot,native_device FROM machine_nics;
DROP TABLE machine_nics;
ALTER TABLE machine_nics_legacy RENAME TO machine_nics;
CREATE UNIQUE INDEX machine_nics_network_mac_unique ON machine_nics(network_name, mac) WHERE mac != '';
CREATE UNIQUE INDEX machine_nics_machine_mac_unique ON machine_nics(machine_id, mac) WHERE mac != '';
CREATE UNIQUE INDEX machine_nics_attachment_id_unique ON machine_nics(machine_id, attachment_id);
CREATE UNIQUE INDEX machine_nics_slot_unique ON machine_nics(machine_id, slot);
