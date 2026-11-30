-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE machine_nics (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    network_id TEXT NOT NULL,
    network_name TEXT NOT NULL,
    mac TEXT NOT NULL,
    ip TEXT NOT NULL,
    PRIMARY KEY (machine_id, ordinal),
    UNIQUE (machine_id, network_name)
);
CREATE UNIQUE INDEX machine_nics_network_mac_unique
    ON machine_nics(network_name, mac) WHERE mac != '';
CREATE UNIQUE INDEX machine_nics_machine_mac_unique
    ON machine_nics(machine_id, mac) WHERE mac != '';
WITH generated(id) AS (
    SELECT lower(
        hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' ||
        substr(hex(randomblob(2)), 2, 3) || '-' ||
        substr('89ab', abs(random() % 4) + 1, 1) ||
        substr(hex(randomblob(2)), 2, 3) || '-' || hex(randomblob(6))
    )
)
INSERT INTO networks (id, name, bridge, mtu, created_at, stack)
SELECT id, 'default', 'vmb' || substr(replace(id, '-', ''), 1, 12), 1500,
       strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), ''
FROM generated
WHERE EXISTS (SELECT 1 FROM machines WHERE network_name = 'default')
  AND NOT EXISTS (SELECT 1 FROM networks WHERE name = 'default');
INSERT INTO machine_nics (machine_id, ordinal, network_id, network_name, mac, ip)
SELECT machines.id, 0, coalesce(networks.id, ''), machines.network_name, machines.mac, machines.ip
FROM machines LEFT JOIN networks ON networks.name = machines.network_name
WHERE machines.network_name != '' OR machines.mac != '' OR machines.ip != '';

CREATE TABLE machine_runtime_nics (
    machine_id TEXT NOT NULL REFERENCES machine_runtimes(machine_id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
    network_id TEXT NOT NULL,
    tap TEXT NOT NULL,
    PRIMARY KEY (machine_id, ordinal)
);
INSERT INTO machine_runtime_nics (machine_id, ordinal, network_id, tap)
SELECT machine_runtimes.machine_id, 0, coalesce(machine_nics.network_id, ''), machine_runtimes.tap
FROM machine_runtimes LEFT JOIN machine_nics
  ON machine_nics.machine_id = machine_runtimes.machine_id AND machine_nics.ordinal = 0
WHERE machine_runtimes.tap != '';

-- +goose Down
DROP TABLE machine_runtime_nics;
DROP TABLE machine_nics;
