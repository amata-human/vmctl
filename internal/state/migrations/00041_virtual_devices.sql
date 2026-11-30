-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE TABLE virtual_devices (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    stack TEXT NOT NULL,
    build TEXT NOT NULL,
    library TEXT NOT NULL,
    descriptor TEXT NOT NULL
);
CREATE TABLE virtual_device_ports (
    device_id TEXT NOT NULL REFERENCES virtual_devices(id) ON DELETE CASCADE,
    port TEXT NOT NULL,
    binding_id TEXT NOT NULL UNIQUE,
    policy TEXT NOT NULL,
    offer TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (device_id, port)
);
CREATE TABLE machine_device_bindings (
    machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    device_id TEXT NOT NULL,
    port TEXT NOT NULL,
    PRIMARY KEY (machine_id, name),
    UNIQUE (device_id, port),
    FOREIGN KEY (device_id, port) REFERENCES virtual_device_ports(device_id, port) ON DELETE RESTRICT
);

-- +goose Down
DROP TABLE machine_device_bindings;
DROP TABLE virtual_device_ports;
DROP TABLE virtual_devices;
