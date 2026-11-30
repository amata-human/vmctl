-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE IF NOT EXISTS machines (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    image TEXT NOT NULL,
    disk_path TEXT NOT NULL,
    arch TEXT NOT NULL,
    profile TEXT NOT NULL,
    machine_type TEXT NOT NULL,
    cpu_model TEXT NOT NULL,
    nic_model TEXT NOT NULL,
    firmware TEXT NOT NULL,
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    network_name TEXT NOT NULL,
    mac TEXT NOT NULL,
    ip TEXT NOT NULL,
    allow_egress INTEGER NOT NULL CHECK (allow_egress IN (0, 1)),
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    vsock_cid INTEGER NOT NULL,
    ssh_user TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('stopped', 'running', 'frozen', '')),
    created_at TEXT NOT NULL,
    stack TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS machines_vsock_cid_unique ON machines(vsock_cid) WHERE vsock_cid != 0;
CREATE UNIQUE INDEX IF NOT EXISTS machines_network_mac_unique ON machines(network_name, mac) WHERE mac != '';
CREATE INDEX IF NOT EXISTS machines_created_at ON machines(created_at, id);
CREATE TABLE IF NOT EXISTS machine_runtimes (
    machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    pid_file TEXT NOT NULL,
    qmp_path TEXT NOT NULL,
    log_path TEXT NOT NULL,
    tap TEXT NOT NULL,
    boot_id TEXT NOT NULL,
    guest_agent_path TEXT NOT NULL,
    serial_path TEXT NOT NULL,
    namespace_pid INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS machine_probe_configs (
    machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    image_probes_json TEXT,
    probe_override_json TEXT,
    probes_json TEXT
);
CREATE TABLE IF NOT EXISTS machine_observations (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    slot TEXT NOT NULL CHECK (slot IN ('readiness', 'health')),
    kind TEXT NOT NULL,
    status TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    boot_id TEXT NOT NULL,
    exit_code INTEGER,
    detail TEXT NOT NULL,
    PRIMARY KEY (machine_id, slot)
);
CREATE TABLE IF NOT EXISTS networks (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    bridge TEXT NOT NULL,
    mtu INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    stack TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS networks_created_at ON networks(created_at, id);
CREATE TABLE IF NOT EXISTS images (
    id TEXT PRIMARY KEY,
    tag TEXT NOT NULL UNIQUE,
    disk_path TEXT NOT NULL,
    format TEXT NOT NULL,
    arch TEXT NOT NULL,
    cpus INTEGER NOT NULL,
    memory_mib INTEGER NOT NULL,
    boot_once_network INTEGER NOT NULL CHECK (boot_once_network IN (0, 1)),
    ssh_user TEXT NOT NULL,
    probes_json TEXT,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS images_created_at ON images(created_at, id);
DROP TABLE IF EXISTS schema_migrations;

-- +goose Down
DROP TABLE IF EXISTS machine_observations;
DROP TABLE IF EXISTS machine_probe_configs;
DROP TABLE IF EXISTS machine_runtimes;
DROP TABLE IF EXISTS machines;
DROP TABLE IF EXISTS networks;
DROP TABLE IF EXISTS images;
