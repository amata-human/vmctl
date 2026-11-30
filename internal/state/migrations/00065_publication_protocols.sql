-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_port_publications RENAME TO old_port_publications;
CREATE TABLE machine_port_publications (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    listen_address TEXT NOT NULL,
    host_port INTEGER NOT NULL CHECK (host_port BETWEEN 1 AND 65535),
    guest_port INTEGER NOT NULL CHECK (guest_port BETWEEN 1 AND 65535),
    protocol TEXT NOT NULL CHECK (protocol IN ('tcp', 'udp')),
    PRIMARY KEY (listen_address, host_port, protocol)
);
INSERT INTO machine_port_publications (machine_id, listen_address, host_port, guest_port, protocol)
SELECT machine_id, listen_address, host_port, guest_port, protocol FROM old_port_publications;
DROP TABLE old_port_publications;
CREATE INDEX machine_port_publications_machine ON machine_port_publications(machine_id, protocol, host_port);

-- +goose Down
ALTER TABLE machine_port_publications RENAME TO old_port_publications;
CREATE TABLE machine_port_publications (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    listen_address TEXT NOT NULL,
    host_port INTEGER NOT NULL CHECK (host_port BETWEEN 1 AND 65535),
    guest_port INTEGER NOT NULL CHECK (guest_port BETWEEN 1 AND 65535),
    protocol TEXT NOT NULL CHECK (protocol IN ('tcp')),
    PRIMARY KEY (listen_address, host_port, protocol)
);
INSERT INTO machine_port_publications (machine_id, listen_address, host_port, guest_port, protocol)
SELECT machine_id, listen_address, host_port, guest_port, protocol FROM old_port_publications;
DROP TABLE old_port_publications;
CREATE INDEX machine_port_publications_machine ON machine_port_publications(machine_id, protocol, host_port);
